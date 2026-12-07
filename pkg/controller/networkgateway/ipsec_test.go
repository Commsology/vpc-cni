package networkgateway

import (
	"context"
	"encoding/json"
	stderrors "errors"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/controller/network"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const ipsecCIDR = "10.240.2.0/24"

// ipsecGateway is an uplink gateway with a floating IP, so a provider gateway
// VPN naming it passes the gateway checks. The UID keys the per-gateway cache,
// so each test gets its own.
func ipsecGateway(t *testing.T) *v1alpha1.VPCNetworkGateway {
	gw := uplinkGateway("gw", "ns", nil)
	gw.UID = types.UID("uid-" + t.Name())
	gw.Status.UplinkMAC, gw.Status.UplinkIP = "fa:16:3e:00:00:01", "10.240.2.4"
	gw.Status.FloatingIP = "150.1.1.1"
	return gw
}

func pskSecret(name string, labelled bool) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Data:       map[string][]byte{"psk": []byte("secret-" + name)},
	}
	if labelled {
		s.Labels = map[string]string{annotations.PSKSecretLabel: "true"}
	}
	return s
}

// certSecret is a labelled kubernetes.io/tls Secret; key "" leaves tls.key out.
func certSecret(name, key string, labelled bool) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Data:       map[string][]byte{"tls.crt": []byte("CERT-PEM")},
	}
	if key != "" {
		s.Data["tls.key"] = []byte(key)
	}
	if labelled {
		s.Labels = map[string]string{annotations.VPNCertSecretLabel: "true"}
	}
	return s
}

func caSecret(name string, labelled bool) *corev1.Secret {
	s := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Data:       map[string][]byte{"ca.crt": []byte("CA-PEM")},
	}
	if labelled {
		s.Labels = map[string]string{annotations.VPNCertSecretLabel: "true"}
	}
	return s
}

func certConn(name, peer, peerNet, cert, ca string) v1alpha1.VPNConnectionSpec {
	return v1alpha1.VPNConnectionSpec{
		Name: name, PeerAddress: peer, PeerNetworks: []string{peerNet},
		CertRef: cert, PeerCARef: ca, PeerID: "CN=" + name,
	}
}

func podVPN(name, gateway string, conns ...v1alpha1.VPNConnectionSpec) *v1alpha1.VPCSiteVPN {
	return &v1alpha1.VPCSiteVPN{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "ns"},
		Spec: v1alpha1.VPCSiteVPNSpec{
			Provider: "gateway", Mode: "route", GatewayRef: gateway,
			LocalNetworks: []string{"10.99.0.0/24"}, Connections: conns,
		},
	}
}

func vpnConn(name, peer, peerNet, secret string) v1alpha1.VPNConnectionSpec {
	return v1alpha1.VPNConnectionSpec{
		Name: name, PeerAddress: peer, PeerNetworks: []string{peerNet},
		PSKRef: &v1alpha1.SecretKeyRef{Name: secret, Key: "psk"},
	}
}

type ipsecRig struct {
	r   *Reconciler
	cl  client.Client
	gw  *v1alpha1.VPCNetworkGateway
	vpc *vpc.MockClient
}

func newIPsecRig(t *testing.T, gw *v1alpha1.VPCNetworkGateway, objs ...client.Object) *ipsecRig {
	t.Helper()
	return newIPsecRigWith(t, gw, interceptor.Funcs{}, objs...)
}

func newIPsecRigWith(t *testing.T, gw *v1alpha1.VPCNetworkGateway, funcs interceptor.Funcs, objs ...client.Object) *ipsecRig {
	t.Helper()
	scheme := rovsTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
	mock := vpc.NewMockClient()
	mock.ListVPCAddressPrefixesFn = func(context.Context, string) ([]vpc.AddressPrefix, error) { return nil, nil }
	return &ipsecRig{gw: gw, cl: cl, vpc: mock, r: &Reconciler{
		Client: cl, Scheme: scheme, GatewayImage: testRouterImage, VPC: mock, VPCID: "vpc-123",
		NetworkResolver: func(context.Context, string, string) (network.ResolvedNetwork, error) {
			return network.ResolvedNetwork{Topology: "LocalNet", SubnetID: "subnet-1", CIDR: ipsecCIDR}, nil
		},
	}}
}

func (g *ipsecRig) ensure(t *testing.T) bool {
	t.Helper()
	on, err := g.r.ensureIPsecSecret(context.Background(), g.gw)
	if err != nil {
		t.Fatalf("ensureIPsecSecret: %v", err)
	}
	return on
}

// secret returns the gateway's IPsec Secret, or nil when there is none.
func (g *ipsecRig) secret(t *testing.T) *corev1.Secret {
	t.Helper()
	s := &corev1.Secret{}
	err := g.cl.Get(context.Background(), types.NamespacedName{Name: "gw-ipsec", Namespace: "ns"}, s)
	if err != nil {
		return nil
	}
	return s
}

func (g *ipsecRig) ids(t *testing.T) map[string]int {
	t.Helper()
	var ij struct {
		IDs map[string]int `json:"ids"`
	}
	if err := json.Unmarshal(g.secret(t).Data["ids.json"], &ij); err != nil {
		t.Fatal(err)
	}
	return ij.IDs
}

func TestIPsecSecret_RenderedFromVPNsNamingTheGateway(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))

	if !rig.ensure(t) {
		t.Fatal("a provider gateway VPN names the gateway: ipsec must be on")
	}
	if !rig.r.ipsecOn(gw) {
		t.Error("ipsecOn must follow the last ensure")
	}
	s := rig.secret(t)
	if s == nil {
		t.Fatal("no gw-ipsec Secret")
	}
	if ipsecSecretName(gw) != "gw-ipsec" {
		t.Errorf("ipsecSecretName = %q", ipsecSecretName(gw))
	}
	conf := string(s.Data["swanctl.conf"])
	for _, want := range []string{"remote_addrs = 198.51.100.7", "local_addrs = 150.1.1.1"} {
		if !strings.Contains(conf, want) {
			t.Errorf("swanctl.conf lacks %q:\n%s", want, conf)
		}
	}
	if !strings.Contains(string(s.Data["tunnels.json"]), `"uplinkGateway": "10.240.2.1"`) {
		t.Errorf("tunnels.json must carry the uplink subnet's gateway:\n%s", s.Data["tunnels.json"])
	}
	if !metav1.IsControlledBy(s, gw) || s.Labels["vpc.rovs.ibm.com/managed-by"] != "networkgateway" {
		t.Errorf("Secret must be owned by the gateway and labelled: owners %+v labels %v", s.OwnerReferences, s.Labels)
	}
	// The admission policy admits the operator's write only for exactly this shape.
	var ref *metav1.OwnerReference
	for i := range s.OwnerReferences {
		if s.OwnerReferences[i].Controller != nil && *s.OwnerReferences[i].Controller {
			ref = &s.OwnerReferences[i]
		}
	}
	if ref == nil || ref.Kind != "VPCNetworkGateway" || ref.Name+"-ipsec" != s.Name ||
		!strings.HasPrefix(ref.APIVersion, "vpc.rovs.ibm.com/") || s.Type != corev1.SecretTypeOpaque ||
		s.Annotations["kubernetes.io/service-account.name"] != "" {
		t.Errorf("Secret does not match the admission policy: type %q owners %+v", s.Type, s.OwnerReferences)
	}

	// Nothing changed: the Secret is not written again.
	rv := s.ResourceVersion
	rig.ensure(t)
	if got := rig.secret(t).ResourceVersion; got != rv {
		t.Errorf("an unchanged config rewrote the Secret: %s -> %s", rv, got)
	}
}

func TestIPsecSecret_IgnoresVPCProviderAndOtherGateways(t *testing.T) {
	gw := ipsecGateway(t)
	vpcVPN := podVPN("vpc", "", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	vpcVPN.Spec.Provider, vpcVPN.Spec.SubnetRef = "vpc", "vpn-subnet"
	deleting := podVPN("gone", "gw", vpnConn("hq", "198.51.100.8", "172.17.0.0/16", "k1"))
	now := metav1.Now()
	deleting.DeletionTimestamp, deleting.Finalizers = &now, []string{"keep"}
	rig := newIPsecRig(t, gw, pskSecret("k1", true), vpcVPN, deleting,
		podVPN("other", "gw2", vpnConn("hq", "198.51.100.9", "172.18.0.0/16", "k1")))

	if rig.ensure(t) {
		t.Error("no provider gateway VPN names this gateway: ipsec must be off")
	}
	if rig.secret(t) != nil {
		t.Error("no Secret without a VPN")
	}
}

func TestIPsecSecret_UnlabelledKeyLeavesConnectionOut(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("good", true), pskSecret("plain", false),
		podVPN("vpn1", "gw",
			vpnConn("a", "198.51.100.7", "172.16.0.0/16", "good"),
			vpnConn("b", "198.51.100.8", "172.17.0.0/16", "plain"),
			vpnConn("c", "198.51.100.9", "172.18.0.0/16", "missing")))

	if !rig.ensure(t) {
		t.Fatal("ipsec must be on")
	}
	conf := string(rig.secret(t).Data["swanctl.conf"])
	if !strings.Contains(conf, "198.51.100.7") {
		t.Errorf("the connection with a labelled key is missing:\n%s", conf)
	}
	for _, peer := range []string{"198.51.100.8", "198.51.100.9", "secret-plain"} {
		if strings.Contains(conf, peer) {
			t.Errorf("%s must be left out:\n%s", peer, conf)
		}
	}
}

func TestIPsecSecret_DeletedWhenLastVPNGoes(t *testing.T) {
	gw := ipsecGateway(t)
	vpn := podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	rig := newIPsecRig(t, gw, pskSecret("k1", true), vpn)
	if !rig.ensure(t) || rig.secret(t) == nil {
		t.Fatal("first VPN: Secret expected")
	}
	if err := rig.cl.Delete(context.Background(), vpn); err != nil {
		t.Fatal(err)
	}
	if rig.ensure(t) {
		t.Error("ipsec must be off once the last VPN is gone")
	}
	if rig.r.ipsecOn(gw) {
		t.Error("ipsecOn must follow the last ensure")
	}
	if rig.secret(t) != nil {
		t.Error("the Secret must be deleted with the last VPN")
	}
}

func TestIPsecSecret_IDsKeptAcrossChanges(t *testing.T) {
	gw := ipsecGateway(t)
	vpn := podVPN("vpn1", "gw",
		vpnConn("a", "198.51.100.7", "172.16.0.0/16", "k1"),
		vpnConn("b", "198.51.100.8", "172.17.0.0/16", "k1"))
	rig := newIPsecRig(t, gw, pskSecret("k1", true), vpn)
	rig.ensure(t)
	before := rig.ids(t)
	if before["vpn1/a"] != 1 || before["vpn1/b"] != 2 {
		t.Fatalf("ids = %v", before)
	}

	// a goes, c comes: b keeps its id and c does not take a's.
	if err := rig.cl.Get(context.Background(), client.ObjectKeyFromObject(vpn), vpn); err != nil {
		t.Fatal(err)
	}
	vpn.Spec.Connections = []v1alpha1.VPNConnectionSpec{
		vpnConn("b", "198.51.100.8", "172.17.0.0/16", "k1"),
		vpnConn("c", "198.51.100.9", "172.18.0.0/16", "k1"),
	}
	if err := rig.cl.Update(context.Background(), vpn); err != nil {
		t.Fatal(err)
	}
	rig.ensure(t)
	after := rig.ids(t)
	if after["vpn1/b"] != 2 || after["vpn1/c"] != 3 {
		t.Errorf("ids = %v, want b=2 c=3", after)
	}
}

// A resolver failure keeps the Secret as it is and the pod as it is: the
// gateway goes on.
func TestIPsecSecret_ResolverErrorKeepsSecret(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))
	rig.ensure(t)
	rv := rig.secret(t).ResourceVersion

	rig.r.setIPsec(gw, false) // as after an operator restart
	rig.r.NetworkResolver = func(context.Context, string, string) (network.ResolvedNetwork, error) {
		return network.ResolvedNetwork{}, stderrors.New("resolver down")
	}
	on, err := rig.r.ensureIPsecSecret(context.Background(), gw)
	if err != nil || !on {
		t.Fatalf("a resolver failure must not fail the gateway: on %v err %v", on, err)
	}
	if !rig.r.ipsecOn(gw) {
		t.Error("ipsecOn must be set before the resolver is asked")
	}
	if s := rig.secret(t); s == nil || s.ResourceVersion != rv {
		t.Error("the Secret must stay as it was")
	}
}

// A key Secret that cannot be read (other than not found) keeps the whole
// config as it was, rather than dropping that connection.
func TestIPsecSecret_PSKReadErrorKeepsSecret(t *testing.T) {
	gw := ipsecGateway(t)
	failing := false
	funcs := interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
		if failing && key.Name == "k1" {
			return stderrors.New("apiserver unavailable")
		}
		return c.Get(ctx, key, obj, opts...)
	}}
	rig := newIPsecRigWith(t, gw, funcs, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))
	rig.ensure(t)
	before := string(rig.secret(t).Data["swanctl.conf"])

	failing = true
	on, err := rig.r.ensureIPsecSecret(context.Background(), gw)
	if err != nil || !on {
		t.Fatalf("a key read failure must not fail the gateway: on %v err %v", on, err)
	}
	failing = false
	if got := string(rig.secret(t).Data["swanctl.conf"]); got != before {
		t.Errorf("the Secret must stay as it was:\n%s", got)
	}
}

// A Secret of the config's name that the gateway does not control is the one
// failure that stops the gateway: the router must not mount it.
func TestIPsecSecret_NotOursFails(t *testing.T) {
	gw := ipsecGateway(t)
	squat := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "gw-ipsec", Namespace: "ns"},
		Data: map[string][]byte{"swanctl.conf": []byte("evil")}}
	rig := newIPsecRig(t, gw, pskSecret("k1", true), squat,
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))
	_, err := rig.r.ensureIPsecSecret(context.Background(), gw)
	if !stderrors.Is(err, errIPsecConfigNotOurs) {
		t.Fatalf("err = %v, want errIPsecConfigNotOurs", err)
	}
	if string(rig.secret(t).Data["swanctl.conf"]) != "evil" {
		t.Error("a Secret the gateway does not control is not overwritten")
	}
}

func TestIPsecSecret_LabelPutBack(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))
	rig.ensure(t)
	s := rig.secret(t)
	s.Labels = nil
	if err := rig.cl.Update(context.Background(), s); err != nil {
		t.Fatal(err)
	}
	rig.ensure(t)
	if got := rig.secret(t).Labels["vpc.rovs.ibm.com/managed-by"]; got != "networkgateway" {
		t.Errorf("managed-by label = %q, want it put back", got)
	}
}

// ipsecPodGateway is a gateway with a route VNI, NAT and a firewall, so every
// part of the script that changes with ipsec is there.
func ipsecPodGateway() *v1alpha1.VPCNetworkGateway {
	gw := routePodGateway()
	port := int32(22)
	gw.Spec.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		{Name: "ssh-in", Direction: "ingress", Action: "allow", Protocol: "tcp", Port: &port},
		{Name: "web-out", Direction: "egress", Action: "allow", Protocol: "tcp"},
	}}
	return gw
}

func ipsecPod(gw *v1alpha1.VPCNetworkGateway) *corev1.Pod {
	pod := buildPod(gw, "img", "c", routePodCIDR)
	addIPsec(pod, gw, routePodCIDR)
	return pod
}

func scriptOf(pod *corev1.Pod) string { return pod.Spec.Containers[0].Command[2] }

func TestIPsecPod_InitLoadsModulesOnlyWithVPN(t *testing.T) {
	gw := ipsecPodGateway()
	plain := buildPod(gw, "img", "c", routePodCIDR)
	on := ipsecPod(gw)

	initCmd := on.Spec.InitContainers[0].Command[2]
	if on.Spec.InitContainers[0].Name != "enable-forwarding" {
		t.Errorf("the init container keeps its name, got %q", on.Spec.InitContainers[0].Name)
	}
	if !strings.HasSuffix(initCmd, "modprobe esp4 && modprobe xfrm_interface") {
		t.Errorf("modules must load last, so a failure fails the init container: %q", initCmd)
	}
	if !strings.Contains(initCmd, "echo 1 > /proc/sys/net/ipv4/conf/default/rp_filter") {
		t.Errorf("new tunnel interfaces need the strict source check: %q", initCmd)
	}
	if on.Spec.InitContainers[0].TerminationMessagePolicy != corev1.TerminationMessageFallbackToLogsOnError {
		t.Errorf("with IPsec the init container's modprobe error must reach Terminated.Message, policy = %q", on.Spec.InitContainers[0].TerminationMessagePolicy)
	}
	if plain.Spec.InitContainers[0].TerminationMessagePolicy != "" {
		t.Errorf("without IPsec the policy stays unset, got %q", plain.Spec.InitContainers[0].TerminationMessagePolicy)
	}
	if strings.Contains(plain.Spec.InitContainers[0].Command[2], "modprobe") {
		t.Error("no modules without a VPN")
	}

	var mods *corev1.Volume
	for i, v := range on.Spec.Volumes {
		if v.HostPath != nil && v.HostPath.Path == "/lib/modules" {
			mods = &on.Spec.Volumes[i]
		}
	}
	if mods == nil || mods.HostPath.Type == nil || *mods.HostPath.Type != corev1.HostPathDirectory {
		t.Fatalf("hostPath /lib/modules (Directory) volume missing: %+v", on.Spec.Volumes)
	}
	im := on.Spec.InitContainers[0].VolumeMounts
	if len(im) != 1 || im[0].Name != mods.Name || im[0].MountPath != "/lib/modules" || !im[0].ReadOnly {
		t.Errorf("init container must mount /lib/modules read-only: %+v", im)
	}
	for _, m := range on.Spec.Containers[0].VolumeMounts {
		if m.Name == mods.Name {
			t.Error("the router container must not see the host's modules")
		}
	}

	var cfg *corev1.Volume
	for i, v := range on.Spec.Volumes {
		if v.Name == "gw-ipsec" {
			cfg = &on.Spec.Volumes[i]
		}
	}
	if cfg == nil || cfg.Secret == nil || cfg.Secret.SecretName != "gw-ipsec" || cfg.Secret.Optional == nil || !*cfg.Secret.Optional {
		t.Fatalf("optional Secret volume gw-ipsec missing: %+v", cfg)
	}
	found := false
	for _, m := range on.Spec.Containers[0].VolumeMounts {
		if m.Name == "gw-ipsec" && m.MountPath == "/etc/gw-ipsec" && m.ReadOnly {
			found = true
		}
	}
	if !found {
		t.Error("router must mount gw-ipsec read-only at /etc/gw-ipsec")
	}
	for _, v := range plain.Spec.Volumes {
		if v.Name == "gw-ipsec" || v.HostPath != nil {
			t.Errorf("no ipsec volumes without a VPN: %+v", v)
		}
	}
}

// The reconciler's pod for a gateway no provider gateway VPN names is byte for
// byte the pod it built before this feature: an upgrade rebuilds nothing.
func TestIPsecPod_NoChangeForGatewayWithoutVPN(t *testing.T) {
	gw := ipsecGateway(t)
	vpcVPN := podVPN("vpc", "", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	vpcVPN.Spec.Provider, vpcVPN.Spec.SubnetRef = "vpc", "vpn-subnet"
	rig := newIPsecRig(t, gw, pskSecret("k1", true), vpcVPN)
	rig.ensure(t)

	want, _ := json.Marshal(buildPod(gw, testRouterImage, "", ipsecCIDR))
	got, _ := json.Marshal(rig.r.buildDesiredPod(gw, ipsecCIDR))
	if string(want) != string(got) {
		t.Errorf("pod changed for a gateway without a provider gateway VPN:\nwant %s\ngot  %s", want, got)
	}
}

func TestIPsecPod_SecondVPNDoesNotChangePod(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))
	rig.ensure(t)
	first := rig.r.buildDesiredPod(gw, ipsecCIDR)

	if err := rig.cl.Create(context.Background(),
		podVPN("vpn2", "gw", vpnConn("branch", "198.51.100.8", "172.17.0.0/16", "k1"))); err != nil {
		t.Fatal(err)
	}
	rig.ensure(t)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(rig.r.buildDesiredPod(gw, ipsecCIDR))
	if string(a) != string(b) {
		t.Error("a second VPN must not change the pod")
	}
	if rig.r.podNeedsRecreation(first, gw, ipsecCIDR) {
		t.Error("a second VPN must not recreate the pod")
	}

	// A certificate VPN is the same: only the Secret changes.
	for _, o := range []client.Object{certSecret("c1", "KEY-PEM", true), caSecret("ca1", true),
		podVPN("vpn3", "gw", certConn("cert", "198.51.100.9", "172.18.0.0/16", "c1", "ca1"))} {
		if err := rig.cl.Create(context.Background(), o); err != nil {
			t.Fatal(err)
		}
	}
	rig.ensure(t)
	c, _ := json.Marshal(rig.r.buildDesiredPod(gw, ipsecCIDR))
	if string(a) != string(c) || rig.r.podNeedsRecreation(first, gw, ipsecCIDR) {
		t.Error("a certificate VPN must not change the pod")
	}
}

func TestIPsecPod_FirstVPNRecreates(t *testing.T) {
	gw := ipsecGateway(t)
	vpn := podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	rig := newIPsecRig(t, gw, pskSecret("k1", true))
	rig.ensure(t)
	plain := rig.r.buildDesiredPod(gw, ipsecCIDR)
	if rig.r.podNeedsRecreation(plain, gw, ipsecCIDR) {
		t.Fatal("a current pod must not be recreated")
	}

	if err := rig.cl.Create(context.Background(), vpn); err != nil {
		t.Fatal(err)
	}
	rig.ensure(t)
	if !rig.r.podNeedsRecreation(plain, gw, ipsecCIDR) {
		t.Error("the first VPN must recreate the pod")
	}
	withVPN := rig.r.buildDesiredPod(gw, ipsecCIDR)
	if rig.r.podNeedsRecreation(withVPN, gw, ipsecCIDR) {
		t.Error("a pod with ipsec must be current while a VPN names the gateway")
	}
	noModules := withVPN.DeepCopy()
	noModules.Spec.InitContainers[0].Command = plain.Spec.InitContainers[0].Command
	if !rig.r.podNeedsRecreation(noModules, gw, ipsecCIDR) {
		t.Error("a pod whose init container loads no modules must be recreated")
	}

	if err := rig.cl.Delete(context.Background(), vpn); err != nil {
		t.Fatal(err)
	}
	rig.ensure(t)
	if !rig.r.podNeedsRecreation(withVPN, gw, ipsecCIDR) {
		t.Error("removing the last VPN must recreate the pod")
	}
}

// lineIndex is the index of the first script line equal to want, or -1.
func lineIndex(script, want string) int {
	for i, l := range strings.Split(script, "\n") {
		if l == want {
			return i
		}
	}
	return -1
}

const peerSet = "'{ type ipv4_addr; flags interval; auto-merge; }'"

func TestIPsecScript_NoNATSetBeforeSNAT(t *testing.T) {
	gw := ipsecPodGateway()
	script := scriptOf(ipsecPod(gw))
	set := lineIndex(script, "nft add set ip nat ipsec_peers "+peerSet)
	noNAT := lineIndex(script, "nft insert rule ip nat postrouting ip daddr @ipsec_peers accept")
	snat := strings.Index(script, " snat to ")
	if set < 0 || noNAT < 0 || snat < 0 {
		t.Fatalf("set %d, no-NAT insert %d, snat %d:\n%s", set, noNAT, snat, script)
	}
	if set > noNAT {
		t.Error("the set must exist before the rule that names it")
	}
	if strings.Contains(scriptOf(buildPod(gw, "img", "c", routePodCIDR)), "ipsec_peers") {
		t.Error("no peer set without a VPN")
	}

	// NAT off: the nat table and its chains are made for the set.
	noNATGW := gw.DeepCopy()
	noNATGW.Spec.NAT = nil
	s := scriptOf(ipsecPod(noNATGW))
	for _, want := range []string{
		"nft add table ip nat",
		"nft add chain ip nat postrouting '{ type nat hook postrouting priority 100; }'",
		"nft add set ip nat ipsec_peers " + peerSet,
	} {
		if lineIndex(s, want) < 0 {
			t.Errorf("NAT off: missing %q:\n%s", want, s)
		}
	}
	if strings.Contains(scriptOf(buildPod(noNATGW, "img", "c", routePodCIDR)), "ip nat") {
		t.Error("NAT off and no VPN: no nat table")
	}
}

func TestIPsecScript_RouteVNIAllowsPeerSet(t *testing.T) {
	gw := ipsecPodGateway()
	s := scriptOf(ipsecPod(gw))
	if lineIndex(s, "nft add set ip gwroute ipsec_peers "+peerSet) < 0 {
		t.Errorf("gwroute needs the peer set:\n%s", s)
	}
	// Peer sources pass only when the packet came out of IPsec; the drop rule
	// is today's, word for word.
	accept := lineIndex(s, `nft add rule ip gwroute forward oifname "net3" meta secpath exists ip saddr @ipsec_peers accept`)
	drop := `nft add rule ip gwroute forward oifname "net3" ip saddr != { 10.99.0.0/24 } drop`
	if accept < 0 || lineIndex(s, drop) < 0 || accept > lineIndex(s, drop) {
		t.Errorf("want the IPsec accept (line %d) before the unchanged drop rule (line %d):\n%s", accept, lineIndex(s, drop), s)
	}
	if strings.Contains(s, "!= @ipsec_peers") {
		t.Errorf("a peer source must not pass the drop rule without IPsec:\n%s", s)
	}
	plain := scriptOf(buildPod(gw, "img", "c", routePodCIDR))
	if lineIndex(plain, drop) < 0 || strings.Contains(plain, "secpath") {
		t.Error("without a VPN the allow-list is today's")
	}

	// No route VNI: no gwroute table at all.
	if strings.Contains(scriptOf(ipsecPod(withoutRouteVNI(gw))), "gwroute") {
		t.Error("a gateway without a route VNI has no gwroute table")
	}
}

func TestIPsecScript_FirewallTreatsTunnelAsUplink(t *testing.T) {
	gw := ipsecPodGateway()
	s := scriptOf(ipsecPod(gw))
	// Each uplink rule twice, uplink then tunnels, next to each other: no
	// wildcard inside a set, which older nftables refuse.
	pairs := [][2]string{
		{`nft add rule ip filter forward iifname "net1" meta l4proto 'tcp' th dport 22 counter 'accept'`,
			`nft add rule ip filter forward iifname "gwx*" meta l4proto 'tcp' th dport 22 counter 'accept'`},
		{`nft add rule ip filter forward oifname "net1" meta l4proto 'tcp' counter 'accept'`,
			`nft add rule ip filter forward oifname "gwx*" meta l4proto 'tcp' counter 'accept'`},
		{`nft add rule ip gwipsec forward oifname "gwx*" tcp flags syn tcp option maxseg size set rt mtu`,
			`nft add rule ip gwipsec forward iifname "gwx*" tcp flags syn tcp option maxseg size set rt mtu`},
	}
	for _, p := range pairs {
		if i := lineIndex(s, p[0]); i < 0 || lineIndex(s, p[1]) != i+1 {
			t.Errorf("want %q right before %q:\n%s", p[0], p[1], s)
		}
	}
	if strings.Contains(s, "{ \"net1\"") {
		t.Errorf("no interface set with a wildcard:\n%s", s)
	}

	// The default egress accept, when no egress rule is written.
	ingressOnly := gw.DeepCopy()
	ingressOnly.Spec.Firewall.Rules = ingressOnly.Spec.Firewall.Rules[:1]
	io := scriptOf(ipsecPod(ingressOnly))
	if i := lineIndex(io, `nft add rule ip filter forward oifname "net1" counter accept`); i < 0 ||
		lineIndex(io, `nft add rule ip filter forward oifname "gwx*" counter accept`) != i+1 {
		t.Errorf("the default egress accept must cover the tunnels:\n%s", io)
	}

	// gw-ipsecd starts on the active member only, beside gw-lbd.
	i := strings.Index(s, "gw-ipsecd &")
	j := strings.Index(s, "gw-lbd &")
	if i < 0 || j < 0 || strings.Contains(s[j:i], "\nfi\n") {
		t.Errorf("gw-ipsecd must start right beside gw-lbd in the active branch:\n%s", s)
	}
	if strings.Contains(scriptOf(buildPod(gw, "img", "c", routePodCIDR)), "gw-ipsecd") {
		t.Error("no gw-ipsecd without a VPN")
	}
}

func TestIPsecScript_IKEAllowed(t *testing.T) {
	gw := ipsecPodGateway()
	gw.Spec.NAT.DNAT = append(gw.Spec.NAT.DNAT, v1alpha1.DNATRule{Protocol: "udp", ExternalPort: 500, InternalAddress: "10.99.0.5", InternalPort: 500})
	s := scriptOf(ipsecPod(gw))
	// Only IKE to the gateway's own public address: a port forward or a
	// one-to-one address may still take UDP 500 and 4500.
	ike := lineIndex(s, `nft insert rule ip nat prerouting iifname "net1" ip daddr '150.1.1.1' udp dport { 500, 4500 } accept`)
	dnat := -1
	for i, l := range strings.Split(s, "\n") {
		if strings.Contains(l, "dport 500 dnat to") {
			dnat = i
		}
	}
	if ike < 0 || dnat < 0 {
		t.Fatalf("IKE accept %d, DNAT %d:\n%s", ike, dnat, s)
	}
	// insert puts it first in prerouting, so no port forward takes IKE; it
	// must run after the DNAT rules are added to stay first.
	if dnat > ike {
		t.Errorf("the IKE insert (line %d) must come after the DNAT rules (line %d)", ike, dnat)
	}

	// No public address yet: no IKE rule, since there is nothing to match.
	noAddr := gw.DeepCopy()
	noAddr.Status.FloatingIP = ""
	if strings.Contains(scriptOf(ipsecPod(noAddr)), "dport { 500, 4500 }") {
		t.Error("no IKE rule without a public address")
	}
}

func TestIPsecWatch_VPNMapsToGateway(t *testing.T) {
	rig := newIPsecRig(t, ipsecGateway(t))
	vpn := podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	if got := rig.r.gatewayOfVPN(context.Background(), vpn); len(got) != 1 || got[0].Name != "gw" || got[0].Namespace != "ns" {
		t.Errorf("VPN wakes %v, want ns/gw", got)
	}
	vpcVPN := podVPN("vpc", "", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	vpcVPN.Spec.Provider, vpcVPN.Spec.SubnetRef = "vpc", "vpn-subnet"
	if got := rig.r.gatewayOfVPN(context.Background(), vpcVPN); len(got) != 0 {
		t.Errorf("a provider vpc VPN wakes no gateway, got %v", got)
	}
}

func TestIPsecSecret_OlderVPNWinsOverlappingPeerNetworks(t *testing.T) {
	gw := ipsecGateway(t)
	older := podVPN("zz-older", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1"))
	older.CreationTimestamp = metav1.NewTime(time.Now().Add(-time.Hour))
	newer := podVPN("aa-newer", "gw", vpnConn("branch", "198.51.100.8", "172.16.1.0/24", "k1"))
	newer.CreationTimestamp = metav1.NewTime(time.Now())
	rig := newIPsecRig(t, gw, pskSecret("k1", true), older, newer)
	rig.ensure(t)
	conf := string(rig.secret(t).Data["swanctl.conf"])
	if !strings.Contains(conf, "198.51.100.7") || strings.Contains(conf, "198.51.100.8") {
		t.Errorf("the older VPN must run and the newer, overlapping one must be left out:\n%s", conf)
	}
}

func TestEnsureIPsecSecret_CertConnection(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, certSecret("c1", "KEY-PEM", true), caSecret("ca1", true),
		podVPN("vpn1", "gw", certConn("hq", "198.51.100.7", "172.16.0.0/16", "c1", "ca1")))

	rig.ensure(t)
	s := rig.secret(t)
	conf := string(s.Data["swanctl.conf"])
	if !strings.Contains(conf, "auth = pubkey") || !strings.Contains(conf, `id = "CN=hq"`) {
		t.Errorf("the certificate connection is missing:\n%s", conf)
	}
	held := map[string]bool{}
	for k, v := range s.Data {
		if strings.HasPrefix(k, "t1-") {
			held[string(v)] = true
		}
	}
	for _, want := range []string{"CERT-PEM", "KEY-PEM", "CA-PEM"} {
		if !held[want] {
			t.Errorf("the Secret must hold a file with %s: %v", want, s.Data)
		}
	}
}

func TestEnsureIPsecSecret_CertWithoutLabelLeftOut(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		certSecret("c1", "KEY-PEM", false), caSecret("ca1", true),
		certSecret("c2", "KEY-PEM", true), caSecret("ca2", false),
		podVPN("vpn1", "gw",
			vpnConn("psk", "198.51.100.6", "172.15.0.0/16", "k1"),
			certConn("nolabel", "198.51.100.7", "172.16.0.0/16", "c1", "ca1"),
			certConn("nocalabel", "198.51.100.8", "172.17.0.0/16", "c2", "ca2")))

	rig.ensure(t)
	conf := string(rig.secret(t).Data["swanctl.conf"])
	if !strings.Contains(conf, "198.51.100.6") {
		t.Errorf("the pre-shared key connection must stay:\n%s", conf)
	}
	for _, peer := range []string{"198.51.100.7", "198.51.100.8"} {
		if strings.Contains(conf, peer) {
			t.Errorf("%s must be left out:\n%s", peer, conf)
		}
	}
}

func TestEnsureIPsecSecret_CertMissingKeyLeftOut(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		certSecret("c1", "", true), caSecret("ca1", true),
		podVPN("vpn1", "gw",
			vpnConn("psk", "198.51.100.6", "172.15.0.0/16", "k1"),
			certConn("nokey", "198.51.100.7", "172.16.0.0/16", "c1", "ca1"),
			certConn("nosecret", "198.51.100.8", "172.17.0.0/16", "absent", "ca1")))

	rig.ensure(t)
	conf := string(rig.secret(t).Data["swanctl.conf"])
	if !strings.Contains(conf, "198.51.100.6") {
		t.Errorf("the pre-shared key connection must stay:\n%s", conf)
	}
	for _, peer := range []string{"198.51.100.7", "198.51.100.8"} {
		if strings.Contains(conf, peer) {
			t.Errorf("%s must be left out:\n%s", peer, conf)
		}
	}
}

func TestEnsureIPsecSecret_PeerOverlapsVPCSubnetLeftOut(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "10.240.2.0/25", "k1")),
		podVPN("vpn2", "gw", vpnConn("branch", "198.51.100.8", "172.17.0.0/16", "k1")))
	rig.vpc.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) {
		return []vpc.Subnet{{Name: "s1", CIDR: "10.240.2.0/24"}}, nil
	}

	rig.ensure(t)
	conf := string(rig.secret(t).Data["swanctl.conf"])
	if strings.Contains(conf, "198.51.100.7") {
		t.Errorf("a peer network inside a VPC subnet must be left out:\n%s", conf)
	}
	if !strings.Contains(conf, "198.51.100.8") {
		t.Errorf("the other VPN must stay:\n%s", conf)
	}
	if n := rig.vpc.Calls["ListSubnets"]; n != 1 {
		t.Errorf("subnets must be read once per pass, read %d times", n)
	}
}

func TestEnsureIPsecSecret_VPCReadFailsKeepsSecret(t *testing.T) {
	gw := ipsecGateway(t)
	rig := newIPsecRig(t, gw, pskSecret("k1", true),
		podVPN("vpn1", "gw", vpnConn("hq", "198.51.100.7", "172.16.0.0/16", "k1")))
	rig.ensure(t)
	rv := rig.secret(t).ResourceVersion

	rig.vpc.ListSubnetsFn = func(context.Context, string) ([]vpc.Subnet, error) { return nil, stderrors.New("vpc down") }
	if err := rig.cl.Create(context.Background(),
		podVPN("vpn2", "gw", vpnConn("branch", "198.51.100.8", "172.17.0.0/16", "k1"))); err != nil {
		t.Fatal(err)
	}
	on, err := rig.r.ensureIPsecSecret(context.Background(), gw)
	if err != nil || !on {
		t.Fatalf("a VPC read failure must not fail the gateway: on %v err %v", on, err)
	}
	if s := rig.secret(t); s == nil || s.ResourceVersion != rv {
		t.Error("the Secret must stay as it was")
	}
}

func TestIPsecScript_TranslationChainsBeforeNoNAT(t *testing.T) {
	script := scriptOf(ipsecPod(ipsecPodGateway()))
	pre := lineIndex(script, "nft add chain ip nat ipsec_xlate_pre")
	post := lineIndex(script, "nft add chain ip nat ipsec_xlate_post")
	noNAT := lineIndex(script, "nft insert rule ip nat postrouting ip daddr @ipsec_peers accept")
	jumpPre := lineIndex(script, "nft insert rule ip nat prerouting jump ipsec_xlate_pre")
	jumpPost := lineIndex(script, "nft insert rule ip nat postrouting jump ipsec_xlate_post")
	if pre < 0 || post < 0 || noNAT < 0 || jumpPre < 0 || jumpPost < 0 {
		t.Fatalf("pre %d post %d noNAT %d jumpPre %d jumpPost %d:\n%s", pre, post, noNAT, jumpPre, jumpPost, script)
	}
	if strings.Contains(script, "nft add chain ip nat ipsec_xlate_pre '{") || strings.Contains(script, "nft add chain ip nat ipsec_xlate_post '{") {
		t.Error("the translation chains are regular chains, with no hook")
	}
	if pre > jumpPre || post > jumpPost {
		t.Error("a chain must exist before the rule that jumps to it")
	}
	if jumpPost < noNAT || jumpPre < noNAT {
		t.Error("the jumps must be inserted after the peer accept, so they sit first in their chains")
	}
}
