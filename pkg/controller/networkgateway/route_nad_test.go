package networkgateway

import (
	"context"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
)

// OVN-Kubernetes makes one logical switch port per (NAD, pod), so the route
// VNI cannot reuse the uplink's NAD: it needs a NAD of its own with the same
// network config. The operator creates it, and removes it with the route VNI.

const uplinkNADConfig = `{"cniVersion":"1.1.0","mtu":9000,"name":"cluster_udn_vlan311","netAttachDefName":"ns/vlan311","physicalNetworkName":"vpc-vlans","role":"secondary","topology":"localnet","type":"ovn-k8s-cni-overlay","vlanID":319}`

func nadWithConfig(ns, name, config string) *unstructured.Unstructured {
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(nadGVK)
	u.SetNamespace(ns)
	u.SetName(name)
	_ = unstructured.SetNestedField(u.Object, config, "spec", "config")
	return u
}

func getNAD(t *testing.T, rig *haRig, ns, name string) (*unstructured.Unstructured, error) {
	t.Helper()
	u := &unstructured.Unstructured{}
	u.SetGroupVersionKind(nadGVK)
	err := rig.cl.Get(context.Background(), types.NamespacedName{Namespace: ns, Name: name}, u)
	return u, err
}

func nadConfig(t *testing.T, u *unstructured.Unstructured) map[string]interface{} {
	t.Helper()
	s, _, _ := unstructured.NestedString(u.Object, "spec", "config")
	var m map[string]interface{}
	if err := json.Unmarshal([]byte(s), &m); err != nil {
		t.Fatalf("NAD config is not JSON: %v", err)
	}
	return m
}

func TestRouteNAD_CreatedWithTheUplinksConfigAndItsOwnName(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")

	nad, err := getNAD(t, rig, "ns", routeNADName(routedGateway("gw", "ns", nil)))
	if err != nil {
		t.Fatalf("route NAD: %v", err)
	}
	var want map[string]interface{}
	_ = json.Unmarshal([]byte(uplinkNADConfig), &want)
	want["netAttachDefName"] = "ns/" + routeNADName(routedGateway("gw", "ns", nil))
	if got := nadConfig(t, nad); !reflect.DeepEqual(got, want) {
		t.Errorf("config\n got %v\nwant %v", got, want)
	}
	if nad.GetLabels()["vpc.rovs.ibm.com/managed-by"] != "networkgateway" || nad.GetAnnotations()["vpc.rovs.ibm.com/gateway"] != "ns/gw" {
		t.Errorf("the NAD must say it is the operator's and whose: labels %v annotations %v", nad.GetLabels(), nad.GetAnnotations())
	}
	if up, _ := getNAD(t, rig, "ns", "vlan311"); up.GetLabels()["vpc.rovs.ibm.com/managed-by"] != "" {
		t.Error("the uplink NAD belongs to the CUDN controller and must not be touched")
	}
}

func TestRouteNAD_NotCreatedWithoutVPCRoutes(t *testing.T) {
	rig := newRoutedRig(t, uplinkGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if _, err := getNAD(t, rig, "ns", routeNADName(routedGateway("gw", "ns", nil))); !errors.IsNotFound(err) {
		t.Errorf("no route NAD without vpcRoutes, Get err = %v", err)
	}
}

func TestRouteNAD_PodAttachmentUsesIt(t *testing.T) {
	gw := routePodGateway()
	atts := buildVNGMultusAttachments(gw, routePodCIDR)
	last := atts[len(atts)-1]
	if last.Name != routeNADName(gw) || last.MAC != gw.Status.RouteMAC || len(last.IPs) != 0 {
		t.Errorf("route attachment = %+v, want the route NAD, MAC only", last)
	}
	if atts[0].Name != gw.Spec.Uplink.Network {
		t.Errorf("net1 stays the uplink NAD: %+v", atts[0])
	}
}

// Gateways from several namespaces can share an uplink namespace. Joining
// namespace and name with "-" is ambiguous (x/a-b and x-a/b), and a clash would
// stop one gateway, so the name carries a hash of namespace/name.
func TestRouteNAD_NamesNeverClash(t *testing.T) {
	name := func(ns, gwName string) string {
		gw := routedGateway(gwName, ns, nil)
		gw.Spec.Uplink.Namespace = "u"
		return routeNADName(gw)
	}
	seen := map[string]string{}
	for _, c := range [][2]string{{"x", "a-b"}, {"x-a", "b"}, {"u", "x-a-b"}, {"u", "gw"}, {"team-a", "gw"}} {
		n := name(c[0], c[1])
		if prev, ok := seen[n]; ok {
			t.Errorf("%s/%s and %s get the same route NAD name %q", c[0], c[1], prev, n)
		}
		seen[n] = c[0] + "/" + c[1]
		if !strings.HasPrefix(n, "vng-"+c[1]+"-") || !strings.HasSuffix(n, "-route") {
			t.Errorf("route NAD name %q should still show the gateway name", n)
		}
	}
}

func TestRouteNAD_DeletedWhenVPCRoutesAreRemoved(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if _, err := getNAD(t, rig, "ns", routeNADName(routedGateway("gw", "ns", nil))); err != nil {
		t.Fatalf("setup: %v", err)
	}
	rig.deleteOrder()
	gw := rig.gateway(t, "gw", "ns")
	gw.Spec.Uplink.VPCRoutes = nil
	if err := rig.cl.Update(context.Background(), gw); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	if _, err := getNAD(t, rig, "ns", routeNADName(gw)); !errors.IsNotFound(err) {
		t.Errorf("route NAD must go with the route VNI, Get err = %v", err)
	}
	if _, err := getNAD(t, rig, "ns", "vlan311"); err != nil {
		t.Errorf("the uplink NAD must stay: %v", err)
	}
}

func TestRouteNAD_DeletedWithTheGateway(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	rig.deleteOrder()
	if err := rig.cl.Delete(context.Background(), rig.gateway(t, "gw", "ns")); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	if _, err := getNAD(t, rig, "ns", routeNADName(routedGateway("gw", "ns", nil))); !errors.IsNotFound(err) {
		t.Errorf("route NAD must go with the gateway, Get err = %v", err)
	}
}

func TestRouteNAD_NoPodWhileTheUplinkNADIsMissing(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	if err := rig.cl.Delete(context.Background(), nadWithConfig("ns", "vlan311", "")); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if got := rig.podNames(t, "ns"); len(got) != 0 {
		t.Errorf("no pod before the route NAD can be made, got %v", got)
	}
	if _, err := getNAD(t, rig, "ns", routeNADName(routedGateway("gw", "ns", nil))); !errors.IsNotFound(err) {
		t.Errorf("no route NAD without an uplink NAD, Get err = %v", err)
	}
	// The uplink NAD appears: the route NAD and the pod follow.
	if err := rig.cl.Create(context.Background(), nadWithConfig("ns", "vlan311", uplinkNADConfig)); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	if got := rig.podNames(t, "ns"); len(got) != 1 {
		t.Errorf("pod expected once the NAD exists, got %v", got)
	}
}

func TestRouteNAD_FollowsAChangeOfTheUplinkConfig(t *testing.T) {
	rig := newRoutedRig(t, routedGateway("gw", "ns", nil), "node-a")
	rig.reconcile(t, "gw", "ns")
	rig.reconcile(t, "gw", "ns")
	up, _ := getNAD(t, rig, "ns", "vlan311")
	_ = unstructured.SetNestedField(up.Object, `{"cniVersion":"1.1.0","mtu":9000,"name":"cluster_udn_vlan311","netAttachDefName":"ns/vlan311","physicalNetworkName":"vpc-vlans","role":"secondary","topology":"localnet","type":"ovn-k8s-cni-overlay","vlanID":320}`, "spec", "config")
	if err := rig.cl.Update(context.Background(), up); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	nad, err := getNAD(t, rig, "ns", routeNADName(routedGateway("gw", "ns", nil)))
	if err != nil {
		t.Fatal(err)
	}
	cfg := nadConfig(t, nad)
	if cfg["vlanID"] != float64(320) || cfg["netAttachDefName"] != "ns/"+routeNADName(routedGateway("gw", "ns", nil)) {
		t.Errorf("route NAD config did not follow the uplink: %v", cfg)
	}
}

func TestRouteNAD_ANADOfThatNameThatIsNotOursIsLeftAlone(t *testing.T) {
	gw := routedGateway("gw", "ns", nil)
	rig := newRoutedRig(t, gw, "node-a")
	if err := rig.cl.Create(context.Background(), nadWithConfig("ns", routeNADName(gw), "{}")); err != nil {
		t.Fatal(err)
	}
	rig.reconcile(t, "gw", "ns")
	nad, _ := getNAD(t, rig, "ns", routeNADName(gw))
	if s, _, _ := unstructured.NestedString(nad.Object, "spec", "config"); s != "{}" {
		t.Errorf("a NAD the operator does not own must not be rewritten: %s", s)
	}
	if got := rig.podNames(t, "ns"); len(got) != 0 {
		t.Errorf("no pod on a foreign NAD, got %v", got)
	}
}
