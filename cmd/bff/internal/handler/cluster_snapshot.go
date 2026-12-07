package handler

import (
	"context"
	"strconv"
	"strings"
	"sync"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/annotations"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/rovs"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

var (
	vniCRDGVR = schema.GroupVersionResource{
		Group: "vpc.rovs.ibm.com", Version: "v1alpha1", Resource: "virtualnetworkinterfaces",
	}
	kubevirtVMGVR = schema.GroupVersionResource{
		Group: "kubevirt.io", Version: "v1", Resource: "virtualmachines",
	}
	kubevirtVMIGVR = schema.GroupVersionResource{
		Group: "kubevirt.io", Version: "v1", Resource: "virtualmachineinstances",
	}
	nadGVR = schema.GroupVersionResource{
		Group: "k8s.cni.cncf.io", Version: "v1", Resource: "network-attachment-definitions",
	}
)

// ClusterSnapshot is everything the topology path engine needs from the
// cluster: every VM and network, not only those this tool created. It is read
// fresh on every request and never cached.
type ClusterSnapshot struct {
	VMs         []VMInfo
	Networks    map[string]NetworkInfo // key "cudn/<name>" or "udn/<ns>/<name>"
	NADs        map[string]string      // "<ns>/<nadName>" -> Networks key ("" if unowned)
	VNICRsByMAC map[string]VNICRInfo   // lower-case MAC
	Gateways    []GatewayInfo
	// LoadBalancers are the VPCLoadBalancers of every namespace.
	LoadBalancers []LoadBalancerInfo
	Mode          string // the operator's cluster mode: "rovs" or "unmanaged"
}

// VMInfo: Phase is the VMI phase ("" with no VMI); PrintableStatus is the
// VM's own status, read whether or not a VMI exists.
type VMInfo struct {
	Namespace, Name, RunStrategy, Phase, PrintableStatus, Node string
	Running, HasVMI                                            bool
	Interfaces                                                 []VMInterface
}

type VMInterface struct {
	Name, NetworkKey, NADRef, IP, MAC string
	Pod                               bool
}

// NetworkInfo: VLAN is the LocalNet access VLAN as a decimal string, or "".
type NetworkInfo struct {
	Key, Name, Namespace, Kind, Topology, Management, SubnetID, SubnetError, SubnetStatus, CIDR, VLAN string
}

type VNICRInfo struct {
	Namespace, Name, VPCID, SyncStatus, WorkerID string
	Attached                                     bool
	SecurityGroupIDs                             []string
}

type GatewayInfo struct {
	Namespace, Name, Phase        string
	PodReady                      bool
	HasUplink                     bool
	UplinkNetworkKey, UplinkVNIID string
	UplinkAttached                bool
	FloatingIP, PARCIDR           string
	NetworkKeys                   []string
	DNAT                          []v1alpha1.DNATRule
	Firewall                      *v1alpha1.GatewayFirewall
	NetworkIPs                    map[string]string
	// DHCPEnabled and DNSEnabled are the gateway-wide switches; NetworkDHCP and
	// NetworkDNS hold a segment's own override, keyed like NetworkKeys.
	DHCPEnabled, DNSEnabled bool
	NetworkDHCP, NetworkDNS map[string]*bool
	// HA is the operator's view of the member pair; nil when HA is off.
	HA *v1alpha1.GatewayHAStatus
	// SiteHold is Warm or PilotLight while a Standby site holds the gateway back.
	SiteHold string
}

func (cl *ClusterSnapshot) isROVS() bool { return cl.Mode == string(rovs.ModeROVS) }

func cudnKey(name string) string { return "cudn/" + name }

func udnKey(ns, name string) string { return "udn/" + ns + "/" + name }

// ReadClusterSnapshot lists all eight kinds in parallel and joins them.
// A missing KubeVirt, NAD or load balancer CRD is treated as empty; any other error fails.
func ReadClusterSnapshot(ctx context.Context, dyn dynamic.Interface) (*ClusterSnapshot, error) {
	type result struct {
		list *unstructured.UnstructuredList
		err  error
	}
	gvrs := []struct {
		gvr        schema.GroupVersionResource
		tolerateNF bool
	}{
		{kubevirtVMGVR, true}, {kubevirtVMIGVR, true}, {nadGVR, true},
		{cudnGVR, false}, {udnGVR, false}, {vniCRDGVR, false}, {vpcNetworkGatewayGVR, false},
		{vpcLoadBalancerGVR, true},
	}
	results := make([]result, len(gvrs))
	var wg sync.WaitGroup
	for i, g := range gvrs {
		wg.Add(1)
		go func(i int, g schema.GroupVersionResource, tolerate bool) {
			defer wg.Done()
			l, err := dyn.Resource(g).Namespace(metav1.NamespaceAll).List(ctx, metav1.ListOptions{})
			if err != nil && tolerate && apierrors.IsNotFound(err) {
				l, err = &unstructured.UnstructuredList{}, nil
			}
			results[i] = result{l, err}
		}(i, g.gvr, g.tolerateNF)
	}
	wg.Wait()
	for _, r := range results {
		if r.err != nil {
			return nil, r.err
		}
	}
	vms, vmis, nads, cudns, udns, vnis, gws, lbs := results[0].list, results[1].list, results[2].list,
		results[3].list, results[4].list, results[5].list, results[6].list, results[7].list

	snap := &ClusterSnapshot{
		Networks:    map[string]NetworkInfo{},
		NADs:        map[string]string{},
		VNICRsByMAC: map[string]VNICRInfo{},
	}

	for i := range cudns.Items {
		o := &cudns.Items[i]
		n := networkInfoFrom(o, "ClusterUserDefinedNetwork", cudnKey(o.GetName()))
		snap.Networks[n.Key] = n
	}
	for i := range udns.Items {
		o := &udns.Items[i]
		n := networkInfoFrom(o, "UserDefinedNetwork", udnKey(o.GetNamespace(), o.GetName()))
		snap.Networks[n.Key] = n
	}

	for i := range nads.Items {
		o := &nads.Items[i]
		key := ""
		for _, ref := range o.GetOwnerReferences() {
			if ref.Kind == "ClusterUserDefinedNetwork" {
				key = cudnKey(ref.Name)
				break
			}
			if ref.Kind == "UserDefinedNetwork" {
				key = udnKey(o.GetNamespace(), ref.Name)
				break
			}
		}
		snap.NADs[o.GetNamespace()+"/"+o.GetName()] = key
	}

	vmiByName := map[string]*unstructured.Unstructured{}
	for i := range vmis.Items {
		o := &vmis.Items[i]
		vmiByName[o.GetNamespace()+"/"+o.GetName()] = o
	}
	for i := range vms.Items {
		snap.VMs = append(snap.VMs, vmInfoFrom(&vms.Items[i], vmiByName[vms.Items[i].GetNamespace()+"/"+vms.Items[i].GetName()], snap.NADs))
	}

	for i := range vnis.Items {
		var v v1alpha1.VirtualNetworkInterface
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(vnis.Items[i].Object, &v); err != nil {
			continue
		}
		mac := strings.ToLower(v.Status.MACAddress)
		if mac == "" {
			continue
		}
		snap.VNICRsByMAC[mac] = VNICRInfo{
			Namespace: v.Namespace, Name: v.Name, VPCID: v.Status.VNIID,
			SyncStatus: v.Status.SyncStatus, WorkerID: v.Status.WorkerID,
			Attached: v.Status.Attached, SecurityGroupIDs: v.Spec.SecurityGroupIDs,
		}
	}

	for i := range gws.Items {
		var g v1alpha1.VPCNetworkGateway
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(gws.Items[i].Object, &g); err != nil {
			continue
		}
		gi := gatewayInfoFrom(&g)
		if u := g.Spec.Uplink; u != nil {
			gi.UplinkNetworkKey = resolveUplinkKey(snap.Networks, u)
		}
		snap.Gateways = append(snap.Gateways, gi)
	}

	for i := range lbs.Items {
		var lb v1alpha1.VPCLoadBalancer
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(lbs.Items[i].Object, &lb); err != nil {
			continue
		}
		snap.LoadBalancers = append(snap.LoadBalancers, loadBalancerInfoFrom(&lb))
	}
	return snap, nil
}

func networkInfoFrom(o *unstructured.Unstructured, kind, key string) NetworkInfo {
	topology, _, _ := unstructured.NestedString(o.Object, "spec", "topology")
	if topology == "" {
		topology, _, _ = unstructured.NestedString(o.Object, "spec", "network", "topology")
	}
	a := o.GetAnnotations()
	return NetworkInfo{
		Key: key, Name: o.GetName(), Namespace: o.GetNamespace(), Kind: kind,
		Topology: topology, Management: NetworkManagement(o),
		SubnetID: a[annotations.SubnetID], SubnetError: a[annotations.SubnetError],
		SubnetStatus: a[annotations.SubnetStatus], CIDR: a[annotations.CIDR],
		VLAN: networkVLAN(o),
	}
}

// networkVLAN reads the LocalNet access VLAN from the network's own spec
// (spec.network.localnet on a CUDN, spec.localnet on a UDN), then from the
// operator's VLAN annotation.
func networkVLAN(o *unstructured.Unstructured) string {
	for _, path := range [][]string{
		{"spec", "network", "localnet", "vlan", "access", "id"},
		{"spec", "localnet", "vlan", "access", "id"},
	} {
		raw, found, _ := unstructured.NestedFieldNoCopy(o.Object, path...)
		if !found {
			continue
		}
		switch id := raw.(type) {
		case int64:
			return strconv.FormatInt(id, 10)
		case float64:
			return strconv.FormatInt(int64(id), 10)
		case string:
			return id
		}
	}
	return o.GetAnnotations()[annotations.VLANID]
}

func vmInfoFrom(vm, vmi *unstructured.Unstructured, nads map[string]string) VMInfo {
	info := VMInfo{Namespace: vm.GetNamespace(), Name: vm.GetName()}
	info.RunStrategy, _, _ = unstructured.NestedString(vm.Object, "spec", "runStrategy")
	if info.RunStrategy == "" {
		if running, found, _ := unstructured.NestedBool(vm.Object, "spec", "running"); found {
			if running {
				info.RunStrategy = "Always"
			} else {
				info.RunStrategy = "Halted"
			}
		}
	}

	info.PrintableStatus, _, _ = unstructured.NestedString(vm.Object, "status", "printableStatus")

	type vmiIface struct{ ip, mac string }
	vmiIfaces := map[string]vmiIface{}
	if vmi != nil {
		info.HasVMI = true
		info.Phase, _, _ = unstructured.NestedString(vmi.Object, "status", "phase")
		info.Node, _, _ = unstructured.NestedString(vmi.Object, "status", "nodeName")
		info.Running = info.Phase == "Running"
		ifs, _, _ := unstructured.NestedSlice(vmi.Object, "status", "interfaces")
		for _, raw := range ifs {
			m, _ := raw.(map[string]interface{})
			name, _ := m["name"].(string)
			ip, _ := m["ipAddress"].(string)
			mac, _ := m["mac"].(string)
			vmiIfaces[name] = vmiIface{ip, strings.ToLower(mac)}
		}
	}

	nets, _, _ := unstructured.NestedSlice(vm.Object, "spec", "template", "spec", "networks")
	if len(nets) == 0 {
		// KubeVirt adds the default pod network itself unless autoattachPodInterface is false.
		if auto, found, _ := unstructured.NestedBool(vm.Object, "spec", "template", "spec", "domain", "devices", "autoattachPodInterface"); !found || auto {
			nets = []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}}
		}
	}
	for _, raw := range nets {
		m, _ := raw.(map[string]interface{})
		name, _ := m["name"].(string)
		iface := VMInterface{Name: name}
		if _, isPod := m["pod"]; isPod {
			iface.Pod = true
		} else if multus, ok := m["multus"].(map[string]interface{}); ok {
			ref, _ := multus["networkName"].(string)
			if !strings.Contains(ref, "/") {
				ref = vm.GetNamespace() + "/" + ref
			}
			iface.NADRef = ref
			iface.NetworkKey = nads[ref]
		}
		if st, ok := vmiIfaces[name]; ok {
			iface.IP, iface.MAC = st.ip, st.mac
		}
		info.Interfaces = append(info.Interfaces, iface)
	}
	return info
}

// resolveUplinkKey mirrors the operator: a CUDN with the uplink's name wins,
// then a UDN of that name in the uplink's namespace.
func resolveUplinkKey(networks map[string]NetworkInfo, u *v1alpha1.UplinkSpec) string {
	if _, ok := networks[cudnKey(u.Network)]; ok {
		return cudnKey(u.Network)
	}
	if u.Namespace != "" {
		return udnKey(u.Namespace, u.Network)
	}
	return cudnKey(u.Network)
}

func gatewayInfoFrom(g *v1alpha1.VPCNetworkGateway) GatewayInfo {
	info := GatewayInfo{
		Namespace: g.Namespace, Name: g.Name, Phase: g.Status.Phase, PodReady: g.Status.PodReady,
		UplinkVNIID: g.Status.UplinkVNIID, UplinkAttached: g.Status.UplinkAttached,
		FloatingIP: g.Status.FloatingIP, PARCIDR: g.Status.PublicAddressRangeCIDR,
		Firewall: g.Spec.Firewall, NetworkIPs: map[string]string{},
		NetworkDHCP: map[string]*bool{}, NetworkDNS: map[string]*bool{},
		HA: g.Status.HighAvailability, SiteHold: g.Status.SiteHold,
	}
	if u := g.Spec.Uplink; u != nil {
		info.HasUplink = true
		if u.Namespace != "" {
			info.UplinkNetworkKey = udnKey(u.Namespace, u.Network)
		} else {
			info.UplinkNetworkKey = cudnKey(u.Network)
		}
	}
	if g.Spec.NAT != nil {
		info.DNAT = g.Spec.NAT.DNAT
	}
	info.DHCPEnabled = g.Spec.DHCP != nil && g.Spec.DHCP.Enabled
	info.DNSEnabled = g.Spec.DNS != nil && g.Spec.DNS.Enabled
	for _, n := range g.Spec.Networks {
		key := cudnKey(n.Name)
		if n.Kind == "UserDefinedNetwork" {
			key = udnKey(n.Namespace, n.Name)
		}
		info.NetworkKeys = append(info.NetworkKeys, key)
		if n.DHCP != nil {
			info.NetworkDHCP[key] = n.DHCP.Enabled
		}
		if n.DNS != nil {
			info.NetworkDNS[key] = n.DNS.Enabled
		}
		if n.Address != "" {
			info.NetworkIPs[key] = strings.SplitN(n.Address, "/", 2)[0]
		}
	}
	return info
}
