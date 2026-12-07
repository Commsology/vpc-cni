package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/gwlb"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

// lbGateway is gateway gw in namespace default on network app-net.
func lbGateway() *v1alpha1.VPCNetworkGateway {
	gw := makeVNG("gw", "default", nil)
	gw.UID = "gw-uid"
	return gw
}

func segmentLB(name string) *v1alpha1.VPCLoadBalancer {
	return &v1alpha1.VPCLoadBalancer{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: v1alpha1.VPCLoadBalancerSpec{
			Exposure:  "segment",
			Placement: v1alpha1.LBPlacement{Gateway: "gw", Network: "app-net"},
			Listeners: []v1alpha1.LBListener{{Name: "web", Protocol: "tcp", Port: 80, Pool: "web"}},
			Pools: []v1alpha1.LBPool{{Name: "web", Protocol: "tcp",
				Members: v1alpha1.LBMembers{Selector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "web"}}, Network: "app-net", Port: 8080},
				Monitor: v1alpha1.LBMonitor{Type: "tcp"}}},
		},
	}
}

func memberVVM(name, ip string) *v1alpha1.VPCVirtualMachine {
	return &v1alpha1.VPCVirtualMachine{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default", Labels: map[string]string{"app": "web"}},
		Spec:       v1alpha1.VPCVirtualMachineSpec{Networks: []v1alpha1.VPCVMNetwork{{Name: "nic", CUDNRef: "app-net"}}},
		Status:     v1alpha1.VPCVirtualMachineStatus{Networks: []v1alpha1.VPCVMNetworkStatus{{Name: "nic", IP: ip}}},
	}
}

func lbReconciler(t *testing.T, objs ...client.Object) (*Reconciler, client.Client) {
	t.Helper()
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(objs...).Build()
	return &Reconciler{Client: cl, Scheme: newTestScheme(), GatewayImage: testRouterImage, ClusterID: "c"}, cl
}

func lbConfigMap(t *testing.T, cl client.Client) *corev1.ConfigMap {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "gw-lb", Namespace: "default"}, cm); err != nil {
		t.Fatal(err)
	}
	return cm
}

func TestEnsureLBConfig_Renders(t *testing.T) {
	gw := lbGateway()
	r, cl := lbReconciler(t, gw, segmentLB("web"), memberVVM("web1", "10.100.0.20"))
	if _, err := r.ensureLBConfig(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	cm := lbConfigMap(t, cl)
	if !strings.Contains(cm.Data["haproxy.cfg"], "backend be:web:web") || !strings.Contains(cm.Data["haproxy.cfg"], "server web1 10.100.0.20:8080") {
		t.Fatalf("haproxy.cfg:\n%s", cm.Data["haproxy.cfg"])
	}
	if !metav1.IsControlledBy(cm, gw) {
		t.Fatal("the gateway must own its load balancer ConfigMap")
	}
}

func TestEnsureLBConfig_RefusedLeftOut(t *testing.T) {
	gw := lbGateway()
	bad := segmentLB("bad")
	bad.Spec.Placement.Network = "nope"
	r, cl := lbReconciler(t, gw, bad)
	if _, err := r.ensureLBConfig(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if cm := lbConfigMap(t, cl); strings.Contains(cm.Data["haproxy.cfg"], "bad") {
		t.Fatalf("a refused load balancer must not be rendered:\n%s", cm.Data["haproxy.cfg"])
	}
}

func TestEnsureLBConfig_NoLBs(t *testing.T) {
	gw := lbGateway()
	r, cl := lbReconciler(t, gw)
	if _, err := r.ensureLBConfig(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	cm := lbConfigMap(t, cl)
	if cm.Data["haproxy.cfg"] != "" || strings.TrimSpace(cm.Data["lb.json"]) != `{"vips":[],"udp":[]}` {
		t.Fatalf("got %v", cm.Data)
	}
}

func TestEnsureLBConfig_NotOurConfigMap(t *testing.T) {
	gw := lbGateway()
	planted := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "gw-lb", Namespace: "default"}, Data: map[string]string{"haproxy.cfg": "evil"}}
	r, _ := lbReconciler(t, gw, segmentLB("web"), planted)
	if _, err := r.ensureLBConfig(context.Background(), gw); err == nil {
		t.Fatal("a ConfigMap the gateway does not control must not be filled")
	}
}

func TestEnsureLBConfig_Certs(t *testing.T) {
	gw := lbGateway()
	l := segmentLB("web")
	l.Spec.Listeners[0] = v1alpha1.LBListener{Name: "https", Protocol: "https", Port: 443, Pool: "web", TLS: &v1alpha1.LBTLS{SecretRef: "web-tls"}}
	l.Spec.Pools[0].Protocol = "http"
	tls := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "default"}, Type: corev1.SecretTypeTLS}
	r, _ := lbReconciler(t, gw, l, tls)
	certs, err := r.ensureLBConfig(context.Background(), gw)
	if err != nil {
		t.Fatal(err)
	}
	if len(certs) != 1 || certs[0] != (gwlb.Cert{Secret: "web-tls", File: "web_https.pem"}) {
		t.Fatalf("certs %v", certs)
	}
	pod := r.buildDesiredMemberPod(gw, "", 0)
	if volume(pod, "gw-lb-tls") == nil {
		t.Fatal("the desired pod must mount the certificate")
	}
}

// layer2World is web1, a running VM labelled app=web on Layer2 network app-net
// with MAC 02:00:00:00:00:01, the network's CUDN and attachment, and the
// gateway's router pod at 10.244.1.5.
func layer2World(gw *v1alpha1.VPCNetworkGateway) []client.Object {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "default", Labels: map[string]string{"net": "on"}}}
	cudn := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1", "kind": "ClusterUserDefinedNetwork",
		"metadata": map[string]interface{}{"name": "app-net", "uid": "cudn-uid"},
		"spec": map[string]interface{}{
			"namespaceSelector": map[string]interface{}{"matchLabels": map[string]interface{}{"net": "on"}},
			"network":           map[string]interface{}{"topology": "Layer2"},
		},
	}}
	yes := true
	nad := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "k8s.cni.cncf.io/v1", "kind": "NetworkAttachmentDefinition"}}
	nad.SetName("app-net")
	nad.SetNamespace("default")
	nad.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "k8s.ovn.org/v1", Kind: "ClusterUserDefinedNetwork", Name: "app-net", UID: "cudn-uid", Controller: &yes}})
	vm := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine",
		"metadata": map[string]interface{}{"name": "web1", "namespace": "default", "labels": map[string]interface{}{"app": "web"}}}}
	vmi := &unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]interface{}{"name": "web1", "namespace": "default"},
		"spec": map[string]interface{}{"networks": []interface{}{
			map[string]interface{}{"name": "seg", "multus": map[string]interface{}{"networkName": "app-net"}}}},
		"status": map[string]interface{}{"phase": "Running", "interfaces": []interface{}{
			map[string]interface{}{"name": "seg", "mac": "02:00:00:00:00:01"}}},
	}}
	return []client.Object{ns, cudn, nad, vm, vmi, readyGatewayPod(gw, "10.244.1.5", true, true)}
}

const layer2Snapshot = `{"segments":{"net1":{"running":true,"hosts":[["02:00:00:00:00:01","10.100.0.30"]]}},"lb":{}}`

// A VM on a Layer2 network with no IPAM is a member by its DHCP lease.
func TestEnsureLBConfig_Layer2FromLeases(t *testing.T) {
	gw := lbGateway()
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	r, cl := lbReconciler(t, append(layer2World(gw), gw, segmentLB("web"))...)
	r.Snapshot = func(context.Context, string) ([]byte, error) { return []byte(layer2Snapshot), nil }
	if _, err := r.ensureLBConfig(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if cm := lbConfigMap(t, cl); !strings.Contains(cm.Data["haproxy.cfg"], "server web1 10.100.0.30:8080") {
		t.Fatalf("haproxy.cfg:\n%s", cm.Data["haproxy.cfg"])
	}
}

// The console preview gets the Layer2 members the router gets, even before
// any load balancer names the gateway.
func TestLeasedWorkloads(t *testing.T) {
	gw := lbGateway()
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true}
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(append(layer2World(gw), gw)...).Build()

	got, err := LeasedWorkloads(context.Background(), cl, gw, []byte(layer2Snapshot))
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name != "web1" || got[0].Labels["app"] != "web" ||
		len(got[0].Ports) != 1 || got[0].Ports[0].Network != "app-net" || got[0].Ports[0].IP != "10.100.0.30" {
		t.Fatalf("want web1 on app-net at 10.100.0.30, got %+v", got)
	}
	if none, err := LeasedWorkloads(context.Background(), cl, gw, nil); err != nil || len(none) != 0 {
		t.Fatalf("an unreadable router leases nothing: %+v %v", none, err)
	}
}

func TestGatewaysForLB(t *testing.T) {
	r, _ := lbReconciler(t)
	got := r.gatewaysForLB(context.Background(), segmentLB("web"))
	if len(got) != 1 || got[0].Name != "gw" || got[0].Namespace != "default" {
		t.Fatalf("got %v", got)
	}
	plain := segmentLB("x")
	plain.Spec.Placement.Gateway = ""
	if got := r.gatewaysForLB(context.Background(), plain); len(got) != 0 {
		t.Fatalf("a load balancer that names no gateway wakes none: %v", got)
	}
}

func TestGatewaysOfLBsIn(t *testing.T) {
	r, _ := lbReconciler(t, segmentLB("web"), segmentLB("api"))
	vmi := &unstructured.Unstructured{Object: map[string]interface{}{"metadata": map[string]interface{}{"name": "x", "namespace": "default"}}}
	if got := r.gatewaysOfLBsIn(context.Background(), vmi); len(got) != 1 || got[0].Name != "gw" {
		t.Fatalf("one gateway, once: %v", got)
	}
}

func TestVMIInterfacesChanged(t *testing.T) {
	base := func(phase, mac string) *unstructured.Unstructured {
		return &unstructured.Unstructured{Object: map[string]interface{}{"status": map[string]interface{}{
			"phase": phase, "guestOSInfo": map[string]interface{}{"name": "x"},
			"interfaces": []interface{}{map[string]interface{}{"name": "seg", "mac": mac, "ipAddress": "1.2.3.4"}}}}}
	}
	if vmiInterfacesChanged(base("Running", "a"), base("Running", "a")) {
		t.Error("nothing the gateway reads changed")
	}
	other := base("Running", "a")
	_ = unstructured.SetNestedField(other.Object, "y", "status", "guestOSInfo", "name")
	if vmiInterfacesChanged(base("Running", "a"), other) {
		t.Error("a guest agent write must not wake the gateway")
	}
	if !vmiInterfacesChanged(base("Running", "a"), base("Running", "b")) || !vmiInterfacesChanged(base("Scheduled", "a"), base("Running", "a")) {
		t.Error("a MAC or phase change must wake the gateway")
	}
}

// A ConfigMap of the router's name that the gateway does not control was
// planted: no router pod may start that mounts it.
func TestReconcile_PlantedLBConfigMapStopsThePod(t *testing.T) {
	vng := makeVNG("gw", "default", nil)
	planted := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "gw-lb", Namespace: "default"}, Data: map[string]string{"haproxy.cfg": "x"}}
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng, planted).WithStatusSubresource(vng).Build()
	r := &Reconciler{NetworkResolver: stubResolver("subnet-test-1"), Client: cl, Scheme: newTestScheme(), VPC: vpc.NewMockClient(), ClusterID: "c", GatewayImage: testRouterImage}
	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}})
	pods := &corev1.PodList{}
	if err := cl.List(context.Background(), pods); err != nil {
		t.Fatal(err)
	}
	if len(pods.Items) != 0 {
		t.Fatalf("no router pod may start while %s is not the gateway's, got %d", "gw-lb", len(pods.Items))
	}
}

// A load balancer whose certificate Secret is missing or not a TLS Secret is
// not rendered, so its Secret is never mounted and cannot stop the router pod.
func TestEnsureLBConfig_BadTLSSecretLeftOut(t *testing.T) {
	gw := lbGateway()
	https := func(name, secret string) *v1alpha1.VPCLoadBalancer {
		l := segmentLB(name)
		l.Spec.Listeners[0] = v1alpha1.LBListener{Name: "https", Protocol: "https", Port: 443, Pool: "web", TLS: &v1alpha1.LBTLS{SecretRef: secret}}
		l.Spec.Pools[0].Protocol = "http"
		return l
	}
	missing := https("missing", "nope")
	opaque := https("opaque", "plain")
	opaque.Spec.Listeners[0].Port = 444
	good := https("good", "web-tls")
	good.Spec.Listeners[0].Port = 445
	secrets := []client.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "plain", Namespace: "default"}, Type: corev1.SecretTypeOpaque},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "default"}, Type: corev1.SecretTypeTLS},
	}
	r, cl := lbReconciler(t, append([]client.Object{gw, missing, opaque, good}, secrets...)...)
	certs, err := r.ensureLBConfig(context.Background(), gw)
	if err != nil {
		t.Fatal(err)
	}
	if len(certs) != 1 || certs[0].Secret != "web-tls" {
		t.Fatalf("only the good Secret may be mounted, got %v", certs)
	}
	cfg := lbConfigMap(t, cl).Data["haproxy.cfg"]
	if strings.Contains(cfg, "fe:missing") || strings.Contains(cfg, "fe:opaque") || !strings.Contains(cfg, "fe:good") {
		t.Fatalf("haproxy.cfg:\n%s", cfg)
	}
	_, refused, err := AdmitLoadBalancers(context.Background(), cl, cl, gw, nil, nil)
	if err != nil || refused["missing"] == "" || refused["opaque"] == "" {
		t.Fatalf("both must be refused with the reason: %v %v", refused, err)
	}
}

func TestAddLBCerts_Optional(t *testing.T) {
	pod := buildPod(makeTestVNG("gw", "default"), testRouterImage, "c", "")
	addLBCerts(pod, []gwlb.Cert{{Secret: "web-tls", File: "web_https.pem"}})
	s := volume(pod, "gw-lb-tls").Projected.Sources[0].Secret
	if s.Optional == nil || !*s.Optional {
		t.Fatal("a Secret deleted later must not stop the router pod from starting")
	}
}

// The operator may get Secrets but not list them, so a cached read would fail
// on a cluster: the certificate check reads through the uncached reader.
func TestEnsureLBConfig_ReadsSecretsUncached(t *testing.T) {
	gw := lbGateway()
	l := segmentLB("web")
	l.Spec.Listeners[0] = v1alpha1.LBListener{Name: "https", Protocol: "https", Port: 443, Pool: "web", TLS: &v1alpha1.LBTLS{SecretRef: "web-tls"}}
	l.Spec.Pools[0].Protocol = "http"
	r, _ := lbReconciler(t, gw, l) // the cached client has no Secret
	tls := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "web-tls", Namespace: "default"}, Type: corev1.SecretTypeTLS}
	r.APIReader = fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(tls).Build()
	certs, err := r.ensureLBConfig(context.Background(), gw)
	if err != nil || len(certs) != 1 {
		t.Fatalf("the Secret must be read through APIReader: certs %v err %v", certs, err)
	}
}

func TestEnsureLBConfig_StaticMemberOffTheGatewayLeftOut(t *testing.T) {
	gw := lbGateway()
	l := segmentLB("web")
	l.Spec.Pools[0].Members.Static = []v1alpha1.LBStaticMember{{Address: "10.243.0.4"}}
	r, cl := lbReconciler(t, gw, l)
	if _, err := r.ensureLBConfig(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if cfg := lbConfigMap(t, cl).Data["haproxy.cfg"]; strings.Contains(cfg, "10.243.0.4") || strings.Contains(cfg, "fe:web") {
		t.Fatalf("a static member off the gateway's networks must not be rendered:\n%s", cfg)
	}
	_, refused, err := AdmitLoadBalancers(context.Background(), cl, cl, gw, nil, nil)
	if err != nil || !strings.HasPrefix(refused["web"], "pools[0].members.static[0].address: ") {
		t.Fatalf("refused %v err %v", refused, err)
	}
}

// A load balancer read that fails must not stop the gateway: the router pod is
// still made. Only a ConfigMap the gateway does not control stops the pass.
func TestReconcile_LBReadErrorKeepsTheRouter(t *testing.T) {
	vng := makeVNG("gw", "default", nil)
	cl := fake.NewClientBuilder().WithScheme(newTestScheme()).WithObjects(vng, segmentLB("web")).WithStatusSubresource(vng).
		WithInterceptorFuncs(interceptor.Funcs{List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if _, ok := list.(*v1alpha1.VPCVirtualMachineList); ok {
				return fmt.Errorf("list failed")
			}
			return c.List(ctx, list, opts...)
		}}).Build()
	r := &Reconciler{NetworkResolver: stubResolver("subnet-test-1"), Client: cl, Scheme: newTestScheme(), VPC: vpc.NewMockClient(), ClusterID: "c", GatewayImage: testRouterImage}
	_, _ = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}})
	pods := &corev1.PodList{}
	if err := cl.List(context.Background(), pods); err != nil {
		t.Fatal(err)
	}
	if len(pods.Items) != 1 {
		t.Fatalf("the router pod must still be made, got %d pods", len(pods.Items))
	}
}
