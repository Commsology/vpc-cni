package networkgateway

import (
	"context"
	"fmt"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1alpha1 "github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func dhcpGateway(leaseTime string, reservations ...v1alpha1.DHCPStaticReservation) *v1alpha1.VPCNetworkGateway {
	gw := makeVNG("gw", "default", nil)
	gw.UID = "gw-uid"
	gw.Spec.DHCP = &v1alpha1.RouterDHCP{Enabled: true, LeaseTime: leaseTime}
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Reservations: reservations}
	return gw
}

func configMapReconciler(t *testing.T, objs ...client.Object) (*Reconciler, func() (*corev1.ConfigMap, error)) {
	t.Helper()
	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build()
	r := &Reconciler{Client: cl, Scheme: scheme, GatewayImage: testRouterImage, ClusterID: "cluster-abc", DNSServers: []string{"161.26.0.7"}}
	get := func() (*corev1.ConfigMap, error) {
		cm := &corev1.ConfigMap{}
		err := cl.Get(context.Background(), types.NamespacedName{Name: "gw-dnsmasq", Namespace: "default"}, cm)
		return cm, err
	}
	return r, get
}

func TestEnsureConfigMap_CreatesWithConfAndManualReservations(t *testing.T) {
	gw := dhcpGateway("6h", v1alpha1.DHCPStaticReservation{MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.50", Hostname: "vm-1"})
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatalf("ensureDnsmasqConfigMap: %v", err)
	}
	cm, err := get()
	if err != nil {
		t.Fatalf("ConfigMap not created: %v", err)
	}
	if !strings.Contains(cm.Data["net1.conf"], "dhcp-range=10.100.0.10,10.100.0.254,6h") {
		t.Errorf("net1.conf missing the pool:\n%s", cm.Data["net1.conf"])
	}
	if got := cm.Data["net1.hosts"]; got != "fa:16:3e:aa:bb:cc,10.100.0.50,vm-1\n" {
		t.Errorf("net1.hosts = %q", got)
	}
}

func TestEnsureConfigMap_VMBindingsReachHostsFileAndRejectionsAreReturned(t *testing.T) {
	gw := dhcpGateway("12h", v1alpha1.DHCPStaticReservation{MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.40", Hostname: "manual-1"})
	gw.Spec.DHCP.AutoReservations = true
	r, get := configMapReconciler(t,
		vvmWith("vm-foo", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"),
		vvmWith("vm-clash", "default", "app-net", "fa:16:3e:aa:bb:cc", "10.100.0.60"),
	)
	res, err := r.ensureDnsmasqConfigMap(context.Background(), gw)
	if err != nil {
		t.Fatalf("ensureDnsmasqConfigMap: %v", err)
	}
	rejected := res.Rejected
	cm, _ := get()
	hosts := cm.Data["net1.hosts"]
	if !strings.Contains(hosts, "fa:16:3e:aa:bb:cc,10.100.0.40,manual-1") {
		t.Errorf("manual reservation missing from net1.hosts: %q", hosts)
	}
	if !strings.Contains(hosts, "fa:16:3e:10:20:30,10.100.0.50,vm-foo") {
		t.Errorf("VM binding missing from net1.hosts: %q", hosts)
	}
	if strings.Contains(hosts, "vm-clash") {
		t.Errorf("a VM whose MAC is reserved manually must not be bound: %q", hosts)
	}
	if len(rejected) != 1 || rejected[0].VM != "vm-clash" {
		t.Errorf("want vm-clash rejected, got %+v", rejected)
	}
}

func TestEnsureConfigMap_VMsIgnoredWhenAutoReservationsOff(t *testing.T) {
	gw := dhcpGateway("12h")
	r, get := configMapReconciler(t, vvmWith("vm-foo", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"))
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	cm, _ := get()
	if cm.Data["net1.hosts"] != "" {
		t.Errorf("autoReservations off must bind no VM, got %q", cm.Data["net1.hosts"])
	}
}

func TestEnsureConfigMap_ListErrorFailsTheEnsure(t *testing.T) {
	gw := dhcpGateway("12h")
	gw.Spec.DHCP.AutoReservations = true
	scheme := newTestScheme()
	cl := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		List: func(context.Context, client.WithWatch, client.ObjectList, ...client.ListOption) error {
			return fmt.Errorf("apiserver down")
		},
	}).Build()
	r := &Reconciler{Client: cl, Scheme: scheme}
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err == nil {
		t.Errorf("a VM list error must fail the ensure so bindings are not silently dropped")
	}
}

func TestEnsureConfigMap_BindingChangeUpdatesDataAndKeepsPod(t *testing.T) {
	v1 := dhcpGateway("12h", v1alpha1.DHCPStaticReservation{MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.50"})
	v2 := dhcpGateway("12h",
		v1alpha1.DHCPStaticReservation{MAC: "fa:16:3e:aa:bb:cc", IP: "10.100.0.50"},
		v1alpha1.DHCPStaticReservation{MAC: "fa:16:3e:aa:bb:dd", IP: "10.100.0.51"})
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), v1); err != nil {
		t.Fatal(err)
	}
	existing := r.buildDesiredPod(v1, "")

	if _, err := r.ensureDnsmasqConfigMap(context.Background(), v2); err != nil {
		t.Fatal(err)
	}
	cm, _ := get()
	if !strings.Contains(cm.Data["net1.hosts"], "fa:16:3e:aa:bb:dd,10.100.0.51") {
		t.Errorf("new binding missing from net1.hosts: %q", cm.Data["net1.hosts"])
	}
	if r.podNeedsRecreation(existing, v2, "") {
		t.Errorf("a new binding must not recreate the router pod")
	}
}

func TestEnsureConfigMap_SettingChangeUpdatesConfAndKeepsPod(t *testing.T) {
	v1 := dhcpGateway("12h")
	v2 := dhcpGateway("6h")
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), v1); err != nil {
		t.Fatal(err)
	}
	existing := r.buildDesiredPod(v1, "")
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), v2); err != nil {
		t.Fatal(err)
	}
	cm, _ := get()
	if !strings.Contains(cm.Data["net1.conf"], ",6h") {
		t.Errorf("net1.conf not updated:\n%s", cm.Data["net1.conf"])
	}
	if r.podNeedsRecreation(existing, v2, "") {
		t.Errorf("a lease-time change must restart dnsmasq only, not recreate the pod")
	}
}

func TestEnsureConfigMap_UnchangedDataIsNotWritten(t *testing.T) {
	gw := dhcpGateway("12h")
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	before, _ := get()
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	after, _ := get()
	if before.ResourceVersion != after.ResourceVersion {
		t.Errorf("same data must not be written again (resourceVersion %s -> %s)", before.ResourceVersion, after.ResourceVersion)
	}
}

func TestEnsureConfigMap_NoDHCPNoConfigMap(t *testing.T) {
	gw := makeVNG("gw", "default", nil)
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	if _, err := get(); !errors.IsNotFound(err) {
		t.Errorf("a gateway with no DHCP must get no ConfigMap, got err=%v", err)
	}
}

// The ConfigMap must exist when the pod that mounts it is created, or the pod
// sticks in ContainerCreating.
func TestReconcile_DHCPGatewayGetsConfigMapBeforePod(t *testing.T) {
	scheme := newTestScheme()
	gw := dhcpGateway("12h")
	cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(gw).WithStatusSubresource(gw).Build()
	r := &Reconciler{
		NetworkResolver: stubResolver("subnet-test-1"),
		Client:          cl, Scheme: scheme, VPC: vpc.NewMockClient(),
		ClusterID: "cluster-abc", GatewayImage: testRouterImage, VPCID: "vpc-123", Zone: "eu-de-1",
	}
	if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: types.NamespacedName{Name: "gw", Namespace: "default"}}); err != nil {
		t.Fatalf("Reconcile: %v", err)
	}
	cm := &corev1.ConfigMap{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "gw-dnsmasq", Namespace: "default"}, cm); err != nil {
		t.Fatalf("ConfigMap not created by Reconcile: %v", err)
	}
	pod := &corev1.Pod{}
	if err := cl.Get(context.Background(), types.NamespacedName{Name: "vng-gw", Namespace: "default"}, pod); err != nil {
		t.Fatalf("pod not created by Reconcile: %v", err)
	}
}

// A VM getting its address must wake the gateways that bind VMs in that
// namespace, so the VM gets its binding without waiting for a periodic requeue.
func TestGatewaysForVM_EnqueuesBindingGatewaysInTheSameNamespace(t *testing.T) {
	withAuto := dhcpGateway("12h")
	withAuto.Spec.DHCP.AutoReservations = true
	noAuto := dhcpGateway("12h")
	noAuto.Name = "no-auto"
	otherNS := dhcpGateway("12h")
	otherNS.Name, otherNS.Namespace = "other", "team-b"
	otherNS.Spec.DHCP.AutoReservations = true

	r, _ := configMapReconciler(t, withAuto, noAuto, otherNS)
	reqs := r.gatewaysForVM(context.Background(), vvmWith("vm-1", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"))
	if len(reqs) != 1 || reqs[0].Name != "gw" || reqs[0].Namespace != "default" {
		t.Errorf("want only default/gw, got %v", reqs)
	}
}

func fakeReservation(mac, ip, host string) v1alpha1.DHCPStaticReservation {
	return v1alpha1.DHCPStaticReservation{MAC: mac, IP: ip, Hostname: host}
}

// A segment may switch DHCP on by itself with no spec.dhcp block. Validation
// lets that through, so the ConfigMap and the pod must both cope with it.
func TestEnsureConfigMap_PerSegmentDHCPWithNoSpecDHCP(t *testing.T) {
	gw := makeVNG("gw", "default", nil)
	gw.UID = "gw-uid"
	on := true
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Enabled: &on}
	if err := validateGateway(gw); err != nil {
		t.Fatalf("precondition: the spec is valid, got %v", err)
	}
	r, get := configMapReconciler(t)
	if _, err := r.ensureDnsmasqConfigMap(context.Background(), gw); err != nil {
		t.Fatalf("ensureDnsmasqConfigMap: %v", err)
	}
	cm, err := get()
	if err != nil || !strings.Contains(cm.Data["net1.conf"], "dhcp-leasefile=") {
		t.Fatalf("the segment must serve DHCP, err=%v conf=%q", err, cm.Data["net1.conf"])
	}
	if !hasLeaseVolume(buildPod(gw, testRouterImage, "cluster-abc", "")) {
		t.Errorf("dnsmasq writes its lease file to %s, so the pod must mount the lease volume", dnsmasqLeaseDir)
	}
}

func hasLeaseVolume(pod *corev1.Pod) bool {
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		if m.MountPath == dnsmasqLeaseDir {
			return true
		}
	}
	return false
}

// A VM binding is made on any DHCP segment of a gateway with autoReservations,
// including one that switches DHCP on by itself, so its VM events must wake it.
func TestGatewaysForVM_EnqueuesAGatewayWhoseSegmentServesDHCP(t *testing.T) {
	gw := dhcpGateway("12h")
	gw.Spec.DHCP.Enabled = false
	gw.Spec.DHCP.AutoReservations = true
	on := true
	gw.Spec.Networks[0].DHCP = &v1alpha1.NetworkDHCP{Enabled: &on}
	r, _ := configMapReconciler(t, gw)
	reqs := r.gatewaysForVM(context.Background(), vvmWith("vm-1", "default", "app-net", "fa:16:3e:10:20:30", "10.100.0.50"))
	if len(reqs) != 1 || reqs[0].Name != "gw" {
		t.Errorf("want default/gw, got %v", reqs)
	}
}
