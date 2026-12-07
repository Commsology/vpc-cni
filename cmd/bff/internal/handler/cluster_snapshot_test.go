package handler

import (
	"context"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	k8stesting "k8s.io/client-go/testing"
)

func snapCreate(t *testing.T, c *fakeDynamic, gvrObj *unstructured.Unstructured, res string) {
	t.Helper()
	var err error
	ns := gvrObj.GetNamespace()
	switch res {
	case "vm":
		_, err = c.Resource(kubevirtVMGVR).Namespace(ns).Create(context.Background(), gvrObj, metav1.CreateOptions{})
	case "vmi":
		_, err = c.Resource(kubevirtVMIGVR).Namespace(ns).Create(context.Background(), gvrObj, metav1.CreateOptions{})
	case "nad":
		_, err = c.Resource(nadGVR).Namespace(ns).Create(context.Background(), gvrObj, metav1.CreateOptions{})
	case "vni":
		_, err = c.Resource(vniCRDGVR).Namespace(ns).Create(context.Background(), gvrObj, metav1.CreateOptions{})
	case "gw":
		_, err = c.Resource(vpcNetworkGatewayGVR).Namespace(ns).Create(context.Background(), gvrObj, metav1.CreateOptions{})
	}
	if err != nil {
		t.Fatalf("create %s: %v", res, err)
	}
}

func snapVM(ns, name string, spec map[string]interface{}) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachine",
		"metadata": map[string]interface{}{"name": name, "namespace": ns},
		"spec":     spec,
	}}
}

func snapNAD(ns, name, ownerKind, ownerName string) *unstructured.Unstructured {
	md := map[string]interface{}{"name": name, "namespace": ns}
	if ownerKind != "" {
		md["ownerReferences"] = []interface{}{map[string]interface{}{
			"apiVersion": "k8s.ovn.org/v1", "kind": ownerKind, "name": ownerName, "uid": "u1",
		}}
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.cni.cncf.io/v1", "kind": "NetworkAttachmentDefinition", "metadata": md,
	}}
}

func vmWithNet(netName string) map[string]interface{} {
	return map[string]interface{}{
		"runStrategy": "Always",
		"template": map[string]interface{}{"spec": map[string]interface{}{
			"domain": map[string]interface{}{"devices": map[string]interface{}{
				"interfaces": []interface{}{map[string]interface{}{"name": "nic1"}},
			}},
			"networks": []interface{}{map[string]interface{}{
				"name": "nic1", "multus": map[string]interface{}{"networkName": netName},
			}},
		}},
	}
}

func snapVMI(ns, name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]interface{}{"name": name, "namespace": ns},
		"status": map[string]interface{}{
			"phase": "Running", "nodeName": "node-a",
			"interfaces": []interface{}{map[string]interface{}{
				"name": "nic1", "ipAddress": "10.0.0.5", "mac": "AA:BB:CC:00:00:01",
			}},
		},
	}}
}

func TestClusterSnapshot_IncludesVMsNotMadeByThisTool(t *testing.T) {
	c := newFakeDynamicClient()
	ctx := context.Background()
	createTestCUDN(t, ctx, c, "net1", "Localnet")
	snapCreate(t, c, snapNAD("vms", "net1", "ClusterUserDefinedNetwork", "net1"), "nad")
	snapCreate(t, c, snapVM("vms", "plain", vmWithNet("net1")), "vm")
	snapCreate(t, c, snapVMI("vms", "plain"), "vmi")

	snap, err := ReadClusterSnapshot(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.VMs) != 1 {
		t.Fatalf("want 1 VM, got %d", len(snap.VMs))
	}
	vm := snap.VMs[0]
	if !vm.Running || vm.Node != "node-a" || vm.Phase != "Running" || vm.RunStrategy != "Always" {
		t.Errorf("bad vm: %+v", vm)
	}
	if len(vm.Interfaces) != 1 {
		t.Fatalf("want 1 interface, got %+v", vm.Interfaces)
	}
	i := vm.Interfaces[0]
	if i.NetworkKey != "cudn/net1" || i.IP != "10.0.0.5" || i.MAC != "aa:bb:cc:00:00:01" || i.NADRef != "vms/net1" {
		t.Errorf("bad interface: %+v", i)
	}
	if snap.NADs["vms/net1"] != "cudn/net1" {
		t.Errorf("NADs: %v", snap.NADs)
	}
	if _, ok := snap.Networks["cudn/net1"]; !ok {
		t.Errorf("Networks: %v", snap.Networks)
	}
}

func TestClusterSnapshot_NetworkNameWithoutNamespaceUsesVMNamespace(t *testing.T) {
	c := newFakeDynamicClient()
	ctx := context.Background()
	snapCreate(t, c, snapNAD("vms", "net1", "ClusterUserDefinedNetwork", "a"), "nad")
	snapCreate(t, c, snapNAD("other", "net1", "ClusterUserDefinedNetwork", "b"), "nad")
	snapCreate(t, c, snapVM("vms", "v", vmWithNet("net1")), "vm")
	snap, err := ReadClusterSnapshot(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	i := snap.VMs[0].Interfaces[0]
	if i.NADRef != "vms/net1" || i.NetworkKey != "cudn/a" {
		t.Errorf("got %+v", i)
	}
}

func TestClusterSnapshot_NetworkNameWithNamespaceUsesIt(t *testing.T) {
	c := newFakeDynamicClient()
	ctx := context.Background()
	snapCreate(t, c, snapNAD("vms", "net1", "ClusterUserDefinedNetwork", "a"), "nad")
	snapCreate(t, c, snapNAD("other", "net1", "UserDefinedNetwork", "b"), "nad")
	snapCreate(t, c, snapVM("vms", "v", vmWithNet("other/net1")), "vm")
	snap, err := ReadClusterSnapshot(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	i := snap.VMs[0].Interfaces[0]
	if i.NADRef != "other/net1" || i.NetworkKey != "udn/other/b" {
		t.Errorf("got %+v", i)
	}
}

func TestClusterSnapshot_PodNetworkInterface(t *testing.T) {
	c := newFakeDynamicClient()
	spec := map[string]interface{}{
		"running": true,
		"template": map[string]interface{}{"spec": map[string]interface{}{
			"networks": []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}},
		}},
	}
	snapCreate(t, c, snapVM("vms", "v", spec), "vm")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if snap.VMs[0].RunStrategy != "Always" {
		t.Errorf("legacy running:true should be Always, got %q", snap.VMs[0].RunStrategy)
	}
	i := snap.VMs[0].Interfaces[0]
	if !i.Pod || i.NetworkKey != "" {
		t.Errorf("got %+v", i)
	}
}

func TestClusterSnapshot_StoppedVMHasInterfacesWithoutAddresses(t *testing.T) {
	c := newFakeDynamicClient()
	ctx := context.Background()
	snapCreate(t, c, snapNAD("vms", "net1", "ClusterUserDefinedNetwork", "a"), "nad")
	spec := vmWithNet("net1")
	delete(spec, "runStrategy")
	spec["running"] = false
	snapCreate(t, c, snapVM("vms", "v", spec), "vm")
	snap, err := ReadClusterSnapshot(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	vm := snap.VMs[0]
	if vm.Running || vm.RunStrategy != "Halted" || len(vm.Interfaces) != 1 {
		t.Fatalf("bad vm: %+v", vm)
	}
	if i := vm.Interfaces[0]; i.IP != "" || i.MAC != "" || i.NetworkKey != "cudn/a" {
		t.Errorf("got %+v", i)
	}
}

func TestClusterSnapshot_ReadsPrintableStatusAndWhetherAVMIExists(t *testing.T) {
	c := newFakeDynamicClient()
	ctx := context.Background()
	starting := snapVM("vms", "starting", vmWithNet("net1"))
	starting.Object["status"] = map[string]interface{}{"printableStatus": "Starting"}
	snapCreate(t, c, starting, "vm")
	vmi := snapVMI("vms", "starting")
	vmi.Object["status"].(map[string]interface{})["phase"] = "Scheduling"
	snapCreate(t, c, vmi, "vmi")
	stopped := snapVM("vms", "stopped", vmWithNet("net1"))
	stopped.Object["status"] = map[string]interface{}{"printableStatus": "Stopped"}
	snapCreate(t, c, stopped, "vm")

	snap, err := ReadClusterSnapshot(ctx, c)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]VMInfo{}
	for _, vm := range snap.VMs {
		got[vm.Name] = vm
	}
	if vm := got["starting"]; vm.PrintableStatus != "Starting" || vm.Phase != "Scheduling" || !vm.HasVMI || vm.Running {
		t.Errorf("starting VM: %+v", vm)
	}
	if vm := got["stopped"]; vm.PrintableStatus != "Stopped" || vm.Phase != "" || vm.HasVMI {
		t.Errorf("stopped VM: %+v", vm)
	}
}

func TestClusterSnapshot_IndexesVNICRsByMAC(t *testing.T) {
	c := newFakeDynamicClient()
	vni := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VirtualNetworkInterface",
		"metadata": map[string]interface{}{"name": "n1", "namespace": "vms"},
		"spec":     map[string]interface{}{"securityGroupIDs": []interface{}{"sg-1"}},
		"status": map[string]interface{}{
			"vniID": "vni-1", "macAddress": "AA:BB:CC:00:00:01", "syncStatus": "Synced",
			"attached": true, "workerID": "w1",
		},
	}}
	snapCreate(t, c, vni, "vni")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	v, ok := snap.VNICRsByMAC["aa:bb:cc:00:00:01"]
	if !ok {
		t.Fatalf("not indexed: %v", snap.VNICRsByMAC)
	}
	if v.VPCID != "vni-1" || !v.Attached || v.WorkerID != "w1" || v.SyncStatus != "Synced" ||
		len(v.SecurityGroupIDs) != 1 || v.Name != "n1" || v.Namespace != "vms" {
		t.Errorf("got %+v", v)
	}
}

func TestClusterSnapshot_ReadsGatewayDNATAndFirewall(t *testing.T) {
	c := newFakeDynamicClient()
	gw := &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VPCNetworkGateway",
		"metadata": map[string]interface{}{"name": "gw", "namespace": "vms"},
		"spec": map[string]interface{}{
			"uplink": map[string]interface{}{"network": "up"},
			"networks": []interface{}{
				map[string]interface{}{"name": "a", "kind": "ClusterUserDefinedNetwork", "address": "10.0.0.1/24"},
				map[string]interface{}{"name": "b", "kind": "UserDefinedNetwork", "namespace": "vms", "address": "10.0.1.1/24"},
			},
			"nat": map[string]interface{}{"dnat": []interface{}{map[string]interface{}{
				"externalPort": int64(443), "internalAddress": "10.0.0.5", "protocol": "tcp", "priority": int64(100),
			}}},
			"firewall": map[string]interface{}{"enabled": true},
		},
		"status": map[string]interface{}{
			"phase": "Ready", "podReady": true, "uplinkVNIID": "vni-up", "uplinkAttached": true,
			"floatingIP": "1.2.3.4", "publicAddressRangeCIDR": "5.6.7.0/28",
		},
	}}
	snapCreate(t, c, gw, "gw")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Gateways) != 1 {
		t.Fatalf("gateways: %v", snap.Gateways)
	}
	g := snap.Gateways[0]
	if !g.HasUplink || g.UplinkNetworkKey != "cudn/up" || g.UplinkVNIID != "vni-up" || !g.UplinkAttached ||
		g.FloatingIP != "1.2.3.4" || g.PARCIDR != "5.6.7.0/28" || g.Phase != "Ready" || !g.PodReady {
		t.Errorf("got %+v", g)
	}
	if len(g.DNAT) != 1 || g.DNAT[0].ExternalPort != 443 || g.Firewall == nil || !g.Firewall.Enabled {
		t.Errorf("dnat/firewall: %+v", g)
	}
	if len(g.NetworkKeys) != 2 || g.NetworkKeys[0] != "cudn/a" || g.NetworkKeys[1] != "udn/vms/b" {
		t.Errorf("keys: %v", g.NetworkKeys)
	}
	if g.NetworkIPs["cudn/a"] != "10.0.0.1" || g.NetworkIPs["udn/vms/b"] != "10.0.1.1" {
		t.Errorf("ips: %v", g.NetworkIPs)
	}
}

func TestClusterSnapshot_AbsentKubevirtCRDIsEmptyButOtherErrorsFail(t *testing.T) {
	c := newFakeDynamicClient()
	c.PrependReactor("list", "virtualmachines", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewNotFound(schema.GroupResource{Group: "kubevirt.io", Resource: "virtualmachines"}, "")
	})
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil || len(snap.VMs) != 0 {
		t.Fatalf("NotFound should be empty: %v %v", snap, err)
	}
	c2 := newFakeDynamicClient()
	c2.PrependReactor("list", "virtualnetworkinterfaces", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "virtualnetworkinterfaces"}, "", nil)
	})
	if _, err := ReadClusterSnapshot(context.Background(), c2); err == nil {
		t.Fatal("expected error")
	}
}

func snapGW(uplinkNS string) *unstructured.Unstructured {
	up := map[string]interface{}{"network": "X"}
	if uplinkNS != "" {
		up["namespace"] = uplinkNS
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "vpc.rovs.ibm.com/v1alpha1", "kind": "VPCNetworkGateway",
		"metadata": map[string]interface{}{"name": "gw", "namespace": "vms"},
		"spec": map[string]interface{}{"uplink": up, "networks": []interface{}{
			map[string]interface{}{"name": "a", "kind": "ClusterUserDefinedNetwork", "address": "10.0.0.1/24"}}},
	}}
}

func TestClusterSnapshot_UplinkWithNamespaceResolvesCUDNFirst(t *testing.T) {
	c := newFakeDynamicClient()
	createTestCUDN(t, context.Background(), c, "X", "Localnet")
	snapCreate(t, c, snapGW("vms"), "gw")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Gateways[0].UplinkNetworkKey; got != "cudn/X" {
		t.Errorf("got %q", got)
	}
}

func TestClusterSnapshot_UDNOnlyUplinkWithNamespaceResolvesToUDN(t *testing.T) {
	c := newFakeDynamicClient()
	createTestUDN(t, context.Background(), c, "vms", "X", "Localnet")
	snapCreate(t, c, snapGW("vms"), "gw")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.Gateways[0].UplinkNetworkKey; got != "udn/vms/X" {
		t.Errorf("got %q", got)
	}
}

// liveImplicitPodVM is shaped like a live VM that declares no networks and no
// interfaces: KubeVirt adds the default pod network itself.
func liveImplicitPodVM(autoattach interface{}) *unstructured.Unstructured {
	devices := map[string]interface{}{}
	if autoattach != nil {
		devices["autoattachPodInterface"] = autoattach
	}
	return snapVM("vms", "implicit", map[string]interface{}{
		"runStrategy": "Always",
		"template":    map[string]interface{}{"spec": map[string]interface{}{"domain": map[string]interface{}{"devices": devices}}},
	})
}

func liveImplicitPodVMI() *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1", "kind": "VirtualMachineInstance",
		"metadata": map[string]interface{}{"name": "implicit", "namespace": "vms"},
		"status": map[string]interface{}{
			"phase": "Running", "nodeName": "node-a",
			"interfaces": []interface{}{map[string]interface{}{
				"name": "default", "interfaceName": "eth0", "ipAddress": "172.23.1.50", "mac": "0A:58:AC:17:02:F3",
			}},
		},
	}}
}

func TestClusterSnapshot_VMWithNoNetworksGetsImplicitPodInterface(t *testing.T) {
	c := newFakeDynamicClient()
	snapCreate(t, c, liveImplicitPodVM(nil), "vm")
	snapCreate(t, c, liveImplicitPodVMI(), "vmi")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	ifs := snap.VMs[0].Interfaces
	if len(ifs) != 1 {
		t.Fatalf("want 1 implicit interface, got %+v", ifs)
	}
	i := ifs[0]
	if i.Name != "default" || !i.Pod || i.IP != "172.23.1.50" || i.MAC != "0a:58:ac:17:02:f3" {
		t.Errorf("got %+v", i)
	}
}

func TestClusterSnapshot_AutoattachPodInterfaceFalseMeansNoInterface(t *testing.T) {
	c := newFakeDynamicClient()
	snapCreate(t, c, liveImplicitPodVM(false), "vm")
	snapCreate(t, c, liveImplicitPodVMI(), "vmi")
	snap, err := ReadClusterSnapshot(context.Background(), c)
	if err != nil {
		t.Fatal(err)
	}
	if got := snap.VMs[0].Interfaces; len(got) != 0 {
		t.Errorf("want no interfaces, got %+v", got)
	}
}

func netObj(kind string, spec map[string]interface{}, annot map[string]interface{}) *unstructured.Unstructured {
	md := map[string]interface{}{"name": "n", "namespace": "vms"}
	if annot != nil {
		md["annotations"] = annot
	}
	return &unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1", "kind": kind, "metadata": md, "spec": spec,
	}}
}

func localnetVLAN(id int64) map[string]interface{} {
	return map[string]interface{}{"role": "Secondary", "vlan": map[string]interface{}{"mode": "Access", "access": map[string]interface{}{"id": id}}}
}

func TestNetworkInfo_VLANFromLocalnetSpec(t *testing.T) {
	cudn := netObj("ClusterUserDefinedNetwork", map[string]interface{}{"network": map[string]interface{}{
		"topology": "Localnet", "localnet": localnetVLAN(190),
	}}, map[string]interface{}{"vpc.rovs.ibm.com/vlan-id": "200"})
	if got := networkInfoFrom(cudn, "ClusterUserDefinedNetwork", "cudn/n").VLAN; got != "190" {
		t.Errorf("CUDN VLAN = %q, want 190", got)
	}
	udn := netObj("UserDefinedNetwork", map[string]interface{}{"topology": "Localnet", "localnet": localnetVLAN(191)}, nil)
	if got := networkInfoFrom(udn, "UserDefinedNetwork", "udn/vms/n").VLAN; got != "191" {
		t.Errorf("UDN VLAN = %q, want 191", got)
	}
}

func TestNetworkInfo_VLANFromAnnotation(t *testing.T) {
	o := netObj("ClusterUserDefinedNetwork", map[string]interface{}{"network": map[string]interface{}{"topology": "Localnet"}},
		map[string]interface{}{"vpc.rovs.ibm.com/vlan-id": "200"})
	if got := networkInfoFrom(o, "ClusterUserDefinedNetwork", "cudn/n").VLAN; got != "200" {
		t.Errorf("VLAN = %q, want 200", got)
	}
}

func TestNetworkInfo_NoVLAN(t *testing.T) {
	o := netObj("ClusterUserDefinedNetwork", map[string]interface{}{"network": map[string]interface{}{"topology": "Localnet"}}, nil)
	if got := networkInfoFrom(o, "ClusterUserDefinedNetwork", "cudn/n").VLAN; got != "" {
		t.Errorf("VLAN = %q, want empty", got)
	}
}

func TestGatewayInfoFrom_CarriesTheHighAvailabilityStatus(t *testing.T) {
	g := &v1alpha1.VPCNetworkGateway{}
	g.Spec.HighAvailability = &v1alpha1.GatewayHA{Mode: "ActiveStandby"}
	g.Status.HighAvailability = &v1alpha1.GatewayHAStatus{
		ActiveMember: 1, StandbyReady: true,
		Members: []v1alpha1.HAMember{{Index: 0, NodeName: "w1", Role: "Standby", Ready: true}, {Index: 1, NodeName: "w2", Role: "Active", Ready: true}},
	}
	got := gatewayInfoFrom(g).HA
	if got == nil || got.ActiveMember != 1 || len(got.Members) != 2 {
		t.Fatalf("got %+v", got)
	}
	if gatewayInfoFrom(&v1alpha1.VPCNetworkGateway{}).HA != nil {
		t.Error("a gateway without HA must carry no HA status")
	}
}

func TestClusterSnapshot_ReadsSiteHold(t *testing.T) {
	g := &v1alpha1.VPCNetworkGateway{}
	g.Status.SiteHold = "Warm"
	if got := gatewayInfoFrom(g).SiteHold; got != "Warm" {
		t.Fatalf("siteHold %q, want Warm", got)
	}
}
