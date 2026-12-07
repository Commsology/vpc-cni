package firewall

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
)

const podNetAnnotation = `{"default":{"ip_addresses":["10.128.2.15/23"],"role":"primary"}}`

// podWithNetworks is a pod with a pod-networks annotation. Like the kubelet,
// it reports the "default" entry's addresses in status.podIPs.
func podWithNetworks(annotation string) corev1.Pod {
	p := corev1.Pod{}
	if annotation != "" {
		p.Annotations = map[string]string{"k8s.ovn.org/pod-networks": annotation}
		for _, a := range annotationEntries(annotation)["default"].IPs {
			p.Status.PodIPs = append(p.Status.PodIPs, corev1.PodIP{IP: strings.SplitN(a, "/", 2)[0]})
		}
	}
	return p
}

type annEntry struct {
	IPs  []string `json:"ip_addresses"`
	Role string   `json:"role"`
}

func annotationEntries(a string) map[string]annEntry {
	var m map[string]annEntry
	_ = json.Unmarshal([]byte(a), &m)
	return m
}

// kvVM is a KubeVirt VirtualMachine. podNet adds a {name: default, pod: {}} network.
func kvVM(ns, name string, labels map[string]string, podNet bool, owner string) unstructured.Unstructured {
	nets := []interface{}{map[string]interface{}{"name": "lan", "multus": map[string]interface{}{"networkName": "vlan250"}}}
	if podNet {
		nets = append(nets, map[string]interface{}{"name": "default", "pod": map[string]interface{}{}})
	}
	u := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachine",
		"spec":       map[string]interface{}{"template": map[string]interface{}{"spec": map[string]interface{}{"networks": nets}}},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetUID(vmUID(ns, name))
	u.SetLabels(labels)
	if owner != "" {
		u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "vpc.rovs.ibm.com/v1alpha1", Kind: "VPCVirtualMachine", Name: owner, UID: vvmUID(ns, owner)}})
	}
	return u
}

// vmUID and vvmUID are the UIDs the fixtures give a KubeVirt VM and a
// VPCVirtualMachine, so owner references can name them.
func vmUID(ns, name string) types.UID  { return types.UID("uid-vm-" + ns + "-" + name) }
func vvmUID(ns, name string) types.UID { return types.UID("uid-vvm-" + ns + "-" + name) }

// podNets is a VM or VMI networks list with the pod network.
func podNets() []interface{} {
	return []interface{}{map[string]interface{}{"name": "default", "pod": map[string]interface{}{}}}
}

// kvVMI is the VirtualMachineInstance of VM name; activePods lists the pod
// UIDs virt-controller trusts as its launcher pods.
func kvVMI(ns, name string, activePods ...string) unstructured.Unstructured {
	return kvVMIWithIPs(ns, name, nil, activePods...)
}

// kvVMIWithIPs also reports ips in status.interfaces, as KubeVirt does.
func kvVMIWithIPs(ns, name string, ips []string, activePods ...string) unstructured.Unstructured {
	active := map[string]interface{}{}
	for _, uid := range activePods {
		active[uid] = "node1"
	}
	var ifaces []interface{}
	if len(ips) > 0 {
		list := make([]interface{}, 0, len(ips))
		for _, ip := range ips {
			list = append(list, ip)
		}
		ifaces = []interface{}{map[string]interface{}{"name": "default", "ipAddress": ips[0], "ipAddresses": list}}
	}
	u := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "kubevirt.io/v1",
		"kind":       "VirtualMachineInstance",
		"spec":       map[string]interface{}{"networks": podNets()},
		"status":     map[string]interface{}{"activePods": active, "interfaces": ifaces},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

// workloads calls Workloads with a VMI for each VM that trusts all its pods.
// Every VM's namespace is known and on the pod network, except the namespaces
// in udn, whose primary network is their own UDN "blue" (see udnNet); a VM
// there gets an IPAMClaim for the address its pod annotation gives on blue.
func workloads(vvms []v1alpha1.VPCVirtualMachine, vms []unstructured.Unstructured, pods []corev1.Pod, udn ...string) []Workload {
	ns := map[string]PrimaryNetwork{}
	for _, v := range vvms {
		ns[v.Namespace] = PrimaryNetwork{}
	}
	for _, v := range vms {
		ns[v.GetNamespace()] = PrimaryNetwork{}
	}
	for _, n := range udn {
		ns[n] = udnNet(n)
	}
	vmis := vmisFor(pods...)
	for i := range vmis {
		// A VMI carries the networks of the VM it runs.
		for _, v := range vms {
			if v.GetNamespace() == vmis[i].GetNamespace() && v.GetName() == vmis[i].GetName() {
				nets, _, _ := unstructured.NestedSlice(v.Object, "spec", "template", "spec", "networks")
				_ = unstructured.SetNestedSlice(vmis[i].Object, nets, "spec", "networks")
			}
		}
	}
	// OVN-Kubernetes writes an IPAMClaim per VM on a primary UDN with
	// persistent IPAM; build one from each udn pod's "<ns>/blue" address.
	var claims []unstructured.Unstructured
	for _, p := range pods {
		for _, n := range udn {
			e, ok := annotationEntries(p.Annotations["k8s.ovn.org/pod-networks"])[n+"/blue"]
			if ok && p.Namespace == n && e.Role == "primary" {
				vm := p.Labels["vm.kubevirt.io/name"]
				claims = append(claims, ipamClaim(n, vm, vm+".blue", e.IPs...))
			}
		}
	}
	return Workloads(vvms, vms, vmis, pods, ns, claims)
}

// udnNet is namespace ns's primary UDN "blue" on 10.100.0.0/16.
func udnNet(ns string) PrimaryNetwork {
	return PrimaryNetwork{Name: ns + "/blue", Subnets: []string{"10.100.0.0/16"}, Shared: "udn:" + ns + "/blue"}
}

// podNS: namespace a exists and is on the pod network.
var podNS = map[string]PrimaryNetwork{"a": {}}

// vmisFor builds one VMI per VM name that trusts every given pod of that VM
// and reports the addresses of each pod's primary network on its interfaces.
func vmisFor(pods ...corev1.Pod) []unstructured.Unstructured {
	byVM := map[[2]string][]string{}
	ips := map[[2]string][]string{}
	var order [][2]string
	for _, p := range pods {
		k := [2]string{p.Namespace, p.Labels["vm.kubevirt.io/name"]}
		if _, seen := byVM[k]; !seen {
			order = append(order, k)
		}
		byVM[k] = append(byVM[k], string(p.UID))
		for _, e := range annotationEntries(p.Annotations["k8s.ovn.org/pod-networks"]) {
			if e.Role == "primary" {
				for _, a := range e.IPs {
					ips[k] = append(ips[k], strings.SplitN(a, "/", 2)[0])
				}
			}
		}
	}
	var out []unstructured.Unstructured
	for _, k := range order {
		out = append(out, kvVMIWithIPs(k[0], k[1], ips[k], byVM[k]...))
	}
	return out
}

func launcher(ns, vm, podName, annotation string, created time.Time, phase corev1.PodPhase) corev1.Pod {
	p := podWithNetworks(annotation)
	p.Namespace = ns
	p.Name = podName
	p.UID = types.UID("uid-" + podName)
	p.Labels = map[string]string{"kubevirt.io": "virt-launcher", "vm.kubevirt.io/name": vm}
	p.CreationTimestamp = metav1.NewTime(created)
	p.Status.Phase = phase
	return p
}

var t0 = time.Unix(1700000000, 0)

func TestWorkloads_PlainVMOnPodNetwork(t *testing.T) {
	got := workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		[]corev1.Pod{launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning)})
	want := []Workload{{
		Namespace: "a", Name: "web", VMName: "web", Labels: map[string]string{"app": "web"},
		Ports: []Port{{Network: "default", IP: "10.128.2.15", Primary: true}},
	}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %+v\nwant %+v", got, want)
	}
}

func TestWorkloads_VMWithoutPodNetworkGetsNoPrimaryPort(t *testing.T) {
	db := vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"})
	got := workloads([]v1alpha1.VPCVirtualMachine{db},
		[]unstructured.Unstructured{
			kvVM("a", "db", nil, false, "db"),
			kvVM("a", "plain", map[string]string{"app": "x"}, false, ""),
		},
		[]corev1.Pod{
			launcher("a", "db", "virt-launcher-db-x", podNetAnnotation, t0, corev1.PodRunning),
			launcher("a", "plain", "virt-launcher-plain-x", podNetAnnotation, t0, corev1.PodRunning),
		})
	if len(got) != 1 || got[0].Name != "db" {
		t.Fatalf("want only the db workload, got %+v", got)
	}
	for _, p := range got[0].Ports {
		if p.Primary || p.Network == PodNetwork {
			t.Fatalf("a VM with no pod network must get no primary port, got %+v", got[0].Ports)
		}
	}
}

func TestWorkloads_VPCVMOwnedVMAddsPrimaryPortToVPCVM(t *testing.T) {
	db := vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"})
	got := workloads([]v1alpha1.VPCVirtualMachine{db},
		[]unstructured.Unstructured{kvVM("a", "db", map[string]string{"own": "label"}, true, "db")},
		[]corev1.Pod{launcher("a", "db", "virt-launcher-db-x", podNetAnnotation, t0, corev1.PodRunning)})
	if len(got) != 1 {
		t.Fatalf("want one workload, got %+v", got)
	}
	w := got[0]
	if w.Name != "db" || !reflect.DeepEqual(w.Labels, map[string]string{"tier": "db"}) {
		t.Fatalf("want the VPCVirtualMachine workload with its labels, got %+v", w)
	}
	want := []Port{
		{Network: "vlan250", Name: "n0", IP: "10.0.0.9"},
		{Network: "default", IP: "10.128.2.15", Primary: true},
	}
	if !reflect.DeepEqual(w.Ports, want) {
		t.Fatalf("ports: got %+v\nwant %+v", w.Ports, want)
	}
}

func TestWorkloads_NewestRunningLauncherPodWins(t *testing.T) {
	older := launcher("a", "web", "virt-launcher-web-a", `{"default":{"ip_addresses":["10.128.2.15/23"],"role":"primary"}}`, t0, corev1.PodRunning)
	newer := launcher("a", "web", "virt-launcher-web-b", `{"default":{"ip_addresses":["10.128.3.7/23"],"role":"primary"}}`, t0.Add(time.Minute), corev1.PodRunning)
	got := workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		[]corev1.Pod{newer, older})
	if len(got) != 1 || len(got[0].Ports) != 1 || got[0].Ports[0].IP != "10.128.3.7" {
		t.Fatalf("want the newer pod's address, got %+v", got)
	}
}

func TestWorkloads_NoRunningPodIsPending(t *testing.T) {
	got := workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		[]corev1.Pod{launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodPending)})
	want := []Port{{Network: PodNetwork, IP: "", Primary: true}}
	if len(got) != 1 || !reflect.DeepEqual(got[0].Ports, want) {
		t.Fatalf("want one pending primary port, got %+v", got)
	}
}

func TestWorkloads_PodNotInActivePodsIgnored(t *testing.T) {
	trusted := launcher("a", "web", "virt-launcher-web-a", podNetAnnotation, t0, corev1.PodRunning)
	forged := launcher("a", "web", "virt-launcher-web-evil", `{"default":{"ip_addresses":["10.128.9.9/23"],"role":"primary"}}`, t0.Add(time.Hour), corev1.PodRunning)
	got := Workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		[]unstructured.Unstructured{kvVMI("a", "web", string(trusted.UID))},
		[]corev1.Pod{forged, trusted}, podNS, nil)
	if len(got) != 1 || len(got[0].Ports) != 1 || got[0].Ports[0].IP != "10.128.2.15" {
		t.Fatalf("want the address of the pod in activePods, got %+v", got)
	}
}

func TestWorkloads_StoppedVMIsNotAMember(t *testing.T) {
	// A VM with no VirtualMachineInstance is stopped: it sends no traffic, so
	// it has no primary port and never holds a rule Pending.
	got := Workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		nil,
		[]corev1.Pod{launcher("a", "web", "virt-launcher-web-a", podNetAnnotation, t0, corev1.PodRunning)}, podNS, nil)
	if len(got) != 0 {
		t.Fatalf("want no workload for a stopped VM, got %+v", got)
	}

	// A stopped VM made by a VPCVirtualMachine keeps only its secondary ports.
	db := vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"})
	got = Workloads([]v1alpha1.VPCVirtualMachine{db},
		[]unstructured.Unstructured{kvVM("a", "db", nil, true, "db")}, nil, nil, podNS, nil)
	if want := []Port{{Network: "vlan250", Name: "n0", IP: "10.0.0.9"}}; len(got) != 1 || !reflect.DeepEqual(got[0].Ports, want) {
		t.Fatalf("want only the secondary port, got %+v", got)
	}
}

func pendingWebWorld() ([]Workload, map[string]Resolved) {
	// web runs (it has an instance) but has no running launcher pod yet.
	vms := Workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		[]unstructured.Unstructured{kvVMI("a", "web")}, nil, podNS, nil)
	return vms, ResolveGroups([]v1alpha1.WorkloadGroup{group("web", map[string]string{"app": "web"})}, vms)
}

func TestCompile_PendingPrimaryPortGetsDenyAll(t *testing.T) {
	vms, groups := pendingWebWorld()
	if m := groups["web"].Members; len(m) != 1 || !m[0].Pending || !m[0].Primary {
		t.Fatalf("want one pending primary member, got %+v", m)
	}
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("lan", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}})),
		denyAll("default-deny", "web"),
	}, groups, vms)
	if len(got) != 1 {
		t.Fatalf("want one deny-all object, got %d", len(got))
	}
	d := got[0]
	if d.Object.GetKind() != "NetworkPolicy" || d.Object.GetAPIVersion() != "networking.k8s.io/v1" {
		t.Errorf("wrong kind: %s %s", d.Object.GetAPIVersion(), d.Object.GetKind())
	}
	if !strings.HasPrefix(d.Object.GetName(), "fw-") || d.Object.GetLabels()[ManagedByLabel] != ManagedByValue {
		t.Errorf("wrong name or label: %q %v", d.Object.GetName(), d.Object.GetLabels())
	}
	spec := specOf(t, d)
	if len(spec.PolicyTypes) != 2 || len(spec.Ingress) != 0 || len(spec.Egress) != 0 {
		t.Errorf("want both policy types and no rules, got %+v", spec)
	}
	sel := spec.PodSelector.MatchExpressions
	if len(sel) != 1 || sel[0].Key != "kubevirt.io/domain" || !reflect.DeepEqual(sel[0].Values, []string{"web"}) {
		t.Errorf("pod selector: got %+v", spec.PodSelector)
	}
}

func TestCompile_PendingPrimaryPortInboundOnlyDeniesBothDirections(t *testing.T) {
	vms, groups := pendingWebWorld()
	deny := allowRule("block", "in", []v1alpha1.FWPeer{{CIDR: "10.0.0.0/8"}})
	deny.Action = "deny"
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"}, deny),
	}, groups, vms)
	if len(got) != 1 {
		t.Fatalf("want one deny-all object, got %d", len(got))
	}
	if spec := specOf(t, got[0]); len(spec.Ingress) != 0 || len(spec.Egress) != 0 || len(spec.PolicyTypes) != 2 {
		t.Fatalf("want deny-all both ways, got %+v", spec)
	}
}

func TestCompile_PendingPrimaryPortGovernedOnlyByAnAllowIsDeniedAll(t *testing.T) {
	// An allow under default allow restricts nothing once the address is
	// known, but while it is not, any rule that governs the port closes it.
	vms, groups := pendingWebWorld()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("lan", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}})),
	}, groups, vms)
	if len(got) != 1 {
		t.Fatalf("want one deny-all object, got %d", len(got))
	}
	if spec := specOf(t, got[0]); len(spec.Ingress) != 0 || len(spec.Egress) != 0 || len(spec.PolicyTypes) != 2 {
		t.Fatalf("want deny-all both ways, got %+v", spec)
	}
}

func TestCompile_PendingPrimaryPortWithNoEnabledRuleGetsNothing(t *testing.T) {
	vms, groups := pendingWebWorld()
	off := allowRule("lan", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}})
	off.Disabled = true
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"}, off),
	}, groups, vms)
	if len(got) != 0 {
		t.Fatalf("want nothing for a port no enabled rule governs, got %d", len(got))
	}
}

func TestEmptyPeers_PrimaryAndSecondaryDefaultDoNotCollide(t *testing.T) {
	// lan is on a secondary CUDN named "default"; web is on the pod network.
	lan := vvm("a", "lan", map[string]string{"all": "y", "lan": "y"}, [2]string{"default", "192.168.5.5"})
	vms := workloads([]v1alpha1.VPCVirtualMachine{lan},
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"all": "y"}, true, "")},
		[]corev1.Pod{launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning)})
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("all", map[string]string{"all": "y"}),
		group("lan", map[string]string{"lan": "y"}),
	}, vms)
	got := EmptyPeers([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"all"},
			allowRule("from-lan", "in", []v1alpha1.FWPeer{{Group: "lan"}})),
	}, groups)
	if want := []string{"a/default (primary)"}; !reflect.DeepEqual(got["app/from-lan"], want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

func TestWorkloads_ForgedPodNetworkAnnotationIgnored(t *testing.T) {
	pod := launcher("a", "web", "virt-launcher-web-x", `{"default":{"ip_addresses":["10.128.9.9/23"],"role":"primary"}}`, t0, corev1.PodRunning)
	pod.Status.PodIPs = []corev1.PodIP{{IP: "10.128.2.15"}}
	got := workloads(nil, []unstructured.Unstructured{kvVM("a", "web", nil, true, "")}, []corev1.Pod{pod})
	if len(got) != 1 || len(got[0].Ports) != 1 || got[0].Ports[0].IP != "10.128.2.15" || got[0].Ports[0].Network != PodNetwork {
		t.Fatalf("want the kubelet's podIP, got %+v", got)
	}
}

const udnAnnotation = `{"default":{"ip_addresses":["10.128.2.15/23"],"role":"infrastructure-locked"},"a/blue":{"ip_addresses":["10.100.0.5/24"],"role":"primary"}}`

func TestWorkloads_UDNWithoutClaimIsPending(t *testing.T) {
	// The annotation and the VMI agree on 10.100.0.5, but no IPAMClaim backs
	// it, so the address is not trusted (ruling S).
	pod := launcher("a", "web", "virt-launcher-web-x", udnAnnotation, t0, corev1.PodRunning)
	got := Workloads(nil, []unstructured.Unstructured{kvVM("a", "web", nil, true, "")},
		[]unstructured.Unstructured{kvVMIWithIPs("a", "web", []string{"10.100.0.5"}, string(pod.UID))},
		[]corev1.Pod{pod}, map[string]PrimaryNetwork{"a": udnNet("a")}, nil)
	if want := []Port{{Network: "a/blue", Primary: true}}; len(got) != 1 || !reflect.DeepEqual(got[0].Ports, want) {
		t.Fatalf("want a pending primary port, got %+v", got)
	}
}

func TestResolveGroups_BareUDNNameMatchesPrimaryUDNPort(t *testing.T) {
	pod := launcher("a", "web", "virt-launcher-web-x", udnAnnotation, t0, corev1.PodRunning)
	vms := workloads(nil, []unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")}, []corev1.Pod{pod}, "a")
	limit := func(nets ...string) func(*v1alpha1.WorkloadGroup) {
		return func(g *v1alpha1.WorkloadGroup) { g.Spec.Networks = nets }
	}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("bare", map[string]string{"app": "web"}, limit("blue")),
		group("full", map[string]string{"app": "web"}, limit("a/blue")),
		group("other", map[string]string{"app": "web"}, limit("green")),
	}, vms)
	for _, name := range []string{"bare", "full"} {
		if m := got[name].Members; len(m) != 1 || m[0].Network != "a/blue" || m[0].IP != "10.100.0.5" {
			t.Errorf("group %s: got %+v", name, m)
		}
	}
	if m := got["other"].Members; len(m) != 0 {
		t.Errorf("group other: got %+v", m)
	}
}

// udnWorld: VMs web and peer in namespace a, and VM other in namespace b,
// each on a primary UDN named blue in its own namespace.
func udnWorld() ([]Workload, map[string]Resolved) {
	ann := func(ns, ip string) string {
		return `{"default":{"ip_addresses":["10.128.2.15/23"],"role":"infrastructure-locked"},"` + ns + `/blue":{"ip_addresses":["` + ip + `/24"],"role":"primary"}}`
	}
	vms := workloads(nil,
		[]unstructured.Unstructured{
			kvVM("a", "web", map[string]string{"app": "web"}, true, ""),
			kvVM("a", "peer", map[string]string{"app": "peer"}, true, ""),
			kvVM("b", "other", map[string]string{"app": "peer"}, true, ""),
		},
		[]corev1.Pod{
			launcher("a", "web", "virt-launcher-web-x", ann("a", "10.100.0.5"), t0, corev1.PodRunning),
			launcher("a", "peer", "virt-launcher-peer-x", ann("a", "10.100.0.6"), t0, corev1.PodRunning),
			launcher("b", "other", "virt-launcher-other-x", ann("b", "10.100.0.7"), t0, corev1.PodRunning),
		}, "a", "b")
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"app": "web"}),
		group("peer", map[string]string{"app": "peer"}),
	}, vms)
	return vms, groups
}

func TestPeerSet_SameNamedUDNInTwoNamespacesDoNotMix(t *testing.T) {
	vms, groups := udnWorld()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("peer-in", "in", []v1alpha1.FWPeer{{Group: "peer"}})),
		denyAll("default-deny", "web"),
	}, groups, vms)
	if len(got) != 1 {
		t.Fatalf("want one object, got %d", len(got))
	}
	spec := specOf(t, got[0])
	if len(spec.Ingress) != 1 || !reflect.DeepEqual(cidrsOf(spec.Ingress[0]), []string{"10.100.0.6/32"}) {
		t.Fatalf("want only the peer on a/blue, got %+v", spec.Ingress)
	}
}

func TestPeerSet_SecondaryCUDNNamedDefaultDoesNotMixWithPodNetwork(t *testing.T) {
	// lan is a VPCVirtualMachine on a secondary CUDN that happens to be named "default".
	lan := vvm("a", "lan", map[string]string{"app": "peer"}, [2]string{"default", "192.168.5.5"})
	vms := workloads([]v1alpha1.VPCVirtualMachine{lan},
		[]unstructured.Unstructured{
			kvVM("a", "web", map[string]string{"app": "web"}, true, ""),
			kvVM("a", "client", map[string]string{"app": "peer"}, true, ""),
		},
		[]corev1.Pod{
			launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning),
			launcher("a", "client", "virt-launcher-client-x", `{"default":{"ip_addresses":["10.128.2.20/23"],"role":"primary"}}`, t0, corev1.PodRunning),
		})
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"app": "web"}),
		group("peer", map[string]string{"app": "peer"}),
	}, vms)
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("peer-in", "in", []v1alpha1.FWPeer{{Group: "peer"}})),
		denyAll("default-deny", "web"),
	}, groups, vms)
	if len(got) != 1 || got[0].Object.GetKind() != "NetworkPolicy" {
		t.Fatalf("want one NetworkPolicy, got %+v", got)
	}
	spec := specOf(t, got[0])
	if len(spec.Ingress) != 1 || !reflect.DeepEqual(cidrsOf(spec.Ingress[0]), []string{"10.128.2.20/32"}) {
		t.Fatalf("want only the pod-network peer, got %+v", spec.Ingress)
	}
}

// podWorld: VM web (app=web) on the pod network at 10.128.2.15, and VM
// client (app=client) on the pod network at 10.128.2.20.
func podWorld() ([]Workload, map[string]Resolved) {
	vms := workloads(nil,
		[]unstructured.Unstructured{
			kvVM("a", "web", map[string]string{"app": "web"}, true, ""),
			kvVM("a", "client", map[string]string{"app": "client"}, true, ""),
		},
		[]corev1.Pod{
			launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning),
			launcher("a", "client", "virt-launcher-client-x", `{"default":{"ip_addresses":["10.128.2.20/23"],"role":"primary"}}`, t0, corev1.PodRunning),
		})
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"app": "web"}),
		group("client", map[string]string{"app": "client"}),
	}, vms)
	return vms, groups
}

func TestCompile_PrimaryPortWritesNetworkPolicy(t *testing.T) {
	vms, groups := podWorld()
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("client-in", "in", []v1alpha1.FWPeer{{Group: "client"}}, v1alpha1.FWService{Protocol: "TCP", Port: 80})),
		denyAll("default-deny", "web"),
	}, groups, vms)

	if len(got) != 1 {
		t.Fatalf("want one object, got %d", len(got))
	}
	d := got[0]
	if d.Object.GetKind() != "NetworkPolicy" || d.Object.GetAPIVersion() != "networking.k8s.io/v1" || d.Object.GetNamespace() != "a" {
		t.Errorf("wrong object identity: %s %s in %q", d.Object.GetAPIVersion(), d.Object.GetKind(), d.Object.GetNamespace())
	}
	if _, has := d.Object.GetAnnotations()["k8s.v1.cni.cncf.io/policy-for"]; has {
		t.Errorf("a NetworkPolicy must not carry policy-for: %v", d.Object.GetAnnotations())
	}
	if d.Object.GetLabels()[ManagedByLabel] != ManagedByValue {
		t.Errorf("missing the ownership label: %v", d.Object.GetLabels())
	}
	if !strings.HasPrefix(d.Object.GetName(), "fw-") {
		t.Errorf("name %q must start with fw-", d.Object.GetName())
	}
	spec := specOf(t, d)
	sel := spec.PodSelector.MatchExpressions
	if len(sel) != 1 || sel[0].Key != "kubevirt.io/domain" || sel[0].Operator != metav1.LabelSelectorOpIn || !reflect.DeepEqual(sel[0].Values, []string{"web"}) {
		t.Errorf("pod selector: got %+v", spec.PodSelector)
	}
	if len(spec.PolicyTypes) != 2 {
		t.Errorf("want both policy types, got %v", spec.PolicyTypes)
	}
	if len(spec.Ingress) != 1 || !reflect.DeepEqual(cidrsOf(spec.Ingress[0]), []string{"10.128.2.20/32"}) {
		t.Errorf("ingress: got %+v", spec.Ingress)
	}
}

func TestCompile_SameRulesOnPrimaryAndSecondaryGiveTwoObjects(t *testing.T) {
	web := vvm("a", "web", map[string]string{"app": "web"}, [2]string{"vlan250", "10.0.0.5"})
	vms := workloads([]v1alpha1.VPCVirtualMachine{web},
		[]unstructured.Unstructured{kvVM("a", "web", nil, true, "web")},
		[]corev1.Pod{launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning)})
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{group("web", map[string]string{"app": "web"})}, vms)
	got := Compile([]v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("any-in", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}})),
		denyAll("default-deny", "web"),
	}, groups, vms)

	if len(got) != 2 {
		t.Fatalf("want two objects, got %d", len(got))
	}
	kinds := map[string]string{}
	for _, d := range got {
		kinds[d.Object.GetKind()] = d.Object.GetName()
	}
	if kinds["MultiNetworkPolicy"] == "" || kinds["NetworkPolicy"] == "" {
		t.Fatalf("want one MultiNetworkPolicy and one NetworkPolicy, got %v", kinds)
	}
	if kinds["MultiNetworkPolicy"] == kinds["NetworkPolicy"] {
		t.Fatalf("the two objects share the name %q", kinds["NetworkPolicy"])
	}
}

func TestPreviewPolicy_PrimaryPortWhy(t *testing.T) {
	vms, _ := podWorld()
	groups := []v1alpha1.WorkloadGroup{
		group("web", map[string]string{"app": "web"}),
		group("client", map[string]string{"app": "client"}),
	}
	cand := rulePolicy("to-web", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		allowRule("lan", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}}),
		allowRule("clients", "in", []v1alpha1.FWPeer{{Group: "client"}}))
	p := PreviewPolicy("c1", groups, nil, vms, cand, NetworkKinds{})
	if p.Error != "" || len(p.Rules) != 2 {
		t.Fatalf("preview = %+v", p)
	}
	if l, ok := layerOf(p.Rules[0], v1alpha1.FWLayerOVN); !ok || l.Network != "default" || l.Why != "NetworkPolicy on the pod network" {
		t.Fatalf("layers = %+v", p.Rules[0].Layers)
	}
	if l, _ := layerOf(p.Rules[1], v1alpha1.FWLayerOVN); l.Why != "NetworkPolicy on the pod network; group client is expanded to 1 address" {
		t.Fatalf("layers = %+v", p.Rules[1].Layers)
	}
}

func TestPreviewPolicy_PrimaryUDNWhy(t *testing.T) {
	a := `{"default":{"ip_addresses":["10.128.2.15/23"],"role":"infrastructure-locked"},"a/blue":{"ip_addresses":["10.100.0.5/24"],"role":"primary"}}`
	vms := workloads(nil,
		[]unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		[]corev1.Pod{launcher("a", "web", "virt-launcher-web-x", a, t0, corev1.PodRunning)}, "a")
	cand := rulePolicy("to-web", v1alpha1.FWCategoryApplication, 10, []string{"web"},
		allowRule("lan", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}}))
	p := PreviewPolicy("c1", []v1alpha1.WorkloadGroup{group("web", map[string]string{"app": "web"})}, nil, vms, cand, NetworkKinds{})
	if l, ok := layerOf(p.Rules[0], v1alpha1.FWLayerOVN); !ok || l.Network != "a/blue" || l.Why != "NetworkPolicy on primary network a/blue" {
		t.Fatalf("preview = %+v", p)
	}
}

func TestEmptyPeers_PrimaryCUDNPeerInOtherNamespaceMarksPending(t *testing.T) {
	vms, groups := udnWorld() // web, peer in a; other (app=peer) in b; all on <ns>/blue
	policies := []v1alpha1.FirewallPolicy{
		rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
			allowRule("peer-in", "in", []v1alpha1.FWPeer{{Group: "peer"}}),
			allowRule("lan-in", "in", []v1alpha1.FWPeer{{CIDR: "192.168.0.0/16"}})),
	}
	got := ForeignPrimaryPeers(policies, groups)
	if want := map[string][]string{"app/peer-in": {"blue"}}; !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	// With the peer group limited to namespace a, nothing is dropped.
	local := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"app": "web"}),
		group("peer", map[string]string{"app": "peer"}, func(g *v1alpha1.WorkloadGroup) { g.Spec.Namespaces = []string{"a"} }),
	}, vms)
	if got := ForeignPrimaryPeers(policies, local); len(got) != 0 {
		t.Fatalf("want nothing for same-namespace peers, got %v", got)
	}
}

func TestWorkloads_ForgedUDNKeyOnUnlabelledNamespaceIgnored(t *testing.T) {
	// The annotation claims a primary UDN, but namespace a has no primary-UDN
	// label, so the VM is on the pod network with the kubelet's address.
	pod := launcher("a", "web", "virt-launcher-web-x", udnAnnotation, t0, corev1.PodRunning)
	got := workloads(nil, []unstructured.Unstructured{kvVM("a", "web", nil, true, "")}, []corev1.Pod{pod})
	if want := []Port{{Network: PodNetwork, IP: "10.128.2.15", Primary: true}}; len(got) != 1 || !reflect.DeepEqual(got[0].Ports, want) {
		t.Fatalf("want the pod network with the podIP, got %+v", got)
	}
}

func TestWorkloads_UnknownNamespaceIsPending(t *testing.T) {
	pod := launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning)
	got := Workloads(nil, []unstructured.Unstructured{kvVM("a", "web", nil, true, "")}, vmisFor(pod), []corev1.Pod{pod}, map[string]PrimaryNetwork{}, nil)
	if want := []Port{{Primary: true}}; len(got) != 1 || !reflect.DeepEqual(got[0].Ports, want) {
		t.Fatalf("want a pending primary port, got %+v", got)
	}
}

// --- trusted primary network (ruling K) ---

func namespace(name string, labels map[string]string) unstructured.Unstructured {
	u := unstructured.Unstructured{Object: map[string]interface{}{"apiVersion": "v1", "kind": "Namespace"}}
	u.SetName(name)
	u.SetLabels(labels)
	return u
}

var udnLabel = map[string]string{"k8s.ovn.org/primary-user-defined-network": "", "env": "prod"}

func udnObj(ns, name, topology, role string, subnets ...string) unstructured.Unstructured {
	spec := map[string]interface{}{"role": role}
	if topology == "layer3" {
		var list []interface{}
		for _, c := range subnets {
			list = append(list, map[string]interface{}{"cidr": c})
		}
		spec["subnets"] = list
	} else {
		var list []interface{}
		for _, c := range subnets {
			list = append(list, c)
		}
		spec["subnets"] = list
	}
	u := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1", "kind": "UserDefinedNetwork",
		"spec": map[string]interface{}{"topology": strings.ToUpper(topology[:1]) + topology[1:], topology: spec},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	return u
}

func cudnObj(name string, match map[string]string, role string, subnets ...string) unstructured.Unstructured {
	var list []interface{}
	for _, c := range subnets {
		list = append(list, c)
	}
	sel := map[string]interface{}{}
	for k, v := range match {
		sel[k] = v
	}
	u := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.ovn.org/v1", "kind": "ClusterUserDefinedNetwork",
		"spec": map[string]interface{}{
			"namespaceSelector": map[string]interface{}{"matchLabels": sel},
			"network":           map[string]interface{}{"topology": "Layer2", "layer2": map[string]interface{}{"role": role, "subnets": list}},
		},
	}}
	u.SetName(name)
	return u
}

func TestPrimaryNetworks(t *testing.T) {
	nss := []unstructured.Unstructured{
		namespace("plain", nil),
		namespace("u2", udnLabel),
		namespace("u3", udnLabel),
		namespace("c", map[string]string{"k8s.ovn.org/primary-user-defined-network": "", "env": "dev"}),
		namespace("two", udnLabel),
		namespace("none", map[string]string{"k8s.ovn.org/primary-user-defined-network": "", "env": "qa"}),
	}
	udns := []unstructured.Unstructured{
		udnObj("u2", "blue", "layer2", "Primary", "10.100.0.0/24"),
		udnObj("u2", "side", "layer2", "Secondary", "10.200.0.0/24"),
		udnObj("u3", "red", "layer3", "Primary", "10.101.0.0/16"),
		udnObj("two", "x", "layer2", "Primary", "10.102.0.0/24"),
		udnObj("two", "y", "layer2", "Primary", "10.103.0.0/24"),
	}
	cudns := []unstructured.Unstructured{
		cudnObj("green", map[string]string{"env": "dev"}, "Primary", "10.110.0.0/16"),
		cudnObj("lan", map[string]string{"env": "dev"}, "Secondary", "10.120.0.0/16"),
	}
	got := PrimaryNetworks(nss, udns, cudns)
	want := map[string]PrimaryNetwork{
		"plain": {},
		"u2":    {Name: "u2/blue", Subnets: []string{"10.100.0.0/24"}, Shared: "udn:u2/blue"},
		"u3":    {Name: "u3/red", Subnets: []string{"10.101.0.0/16"}, Shared: "udn:u3/red"},
		"c":     {Name: "c/green", Subnets: []string{"10.110.0.0/16"}, Shared: "cudn:green"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got  %+v\nwant %+v", got, want)
	}
}

// --- primary UDN address sources (ruling L) ---

func ipamClaim(ns, vm, name string, ips ...string) unstructured.Unstructured {
	var list []interface{}
	for _, ip := range ips {
		list = append(list, ip)
	}
	u := unstructured.Unstructured{Object: map[string]interface{}{
		"apiVersion": "k8s.cni.cncf.io/v1alpha1", "kind": "IPAMClaim",
		"status": map[string]interface{}{"ips": list},
	}}
	u.SetNamespace(ns)
	u.SetName(name)
	u.SetOwnerReferences([]metav1.OwnerReference{{APIVersion: "kubevirt.io/v1", Kind: "VirtualMachine", Name: vm, UID: vmUID(ns, vm)}})
	return u
}

// udnWeb is VM web in namespace a on its primary UDN a/blue. Its pod
// annotation and its VMI both give 10.100.0.5; only claims can vouch.
func udnWeb(claims ...unstructured.Unstructured) []Workload {
	pod := launcher("a", "web", "virt-launcher-web-x", udnAnnotation, t0, corev1.PodRunning)
	return Workloads(nil, []unstructured.Unstructured{kvVM("a", "web", nil, true, "")},
		[]unstructured.Unstructured{kvVMIWithIPs("a", "web", []string{"10.100.0.5"}, string(pod.UID))},
		[]corev1.Pod{pod}, map[string]PrimaryNetwork{"a": udnNet("a")}, claims)
}

func portIP(t *testing.T, got []Workload) Port {
	t.Helper()
	if len(got) != 1 || len(got[0].Ports) != 1 {
		t.Fatalf("want one workload with one port, got %+v", got)
	}
	return got[0].Ports[0]
}

func TestWorkloads_UDNAddressComesFromIPAMClaim(t *testing.T) {
	// The claim decides; the annotation's and the VMI's 10.100.0.5 are not read.
	p := portIP(t, udnWeb(ipamClaim("a", "web", "web.blue", "10.100.0.9/16")))
	if p != (Port{Network: "a/blue", IP: "10.100.0.9", Primary: true}) {
		t.Fatalf("got %+v", p)
	}
}

func TestWorkloads_IPAMClaimOfAnotherVMIsIgnored(t *testing.T) {
	p := portIP(t, udnWeb(ipamClaim("a", "other", "other.blue", "10.100.0.9/16")))
	if p != (Port{Network: "a/blue", Primary: true}) {
		t.Fatalf("want pending, got %+v", p)
	}
}

func TestWorkloads_ClaimOutsideSubnetsIsPending(t *testing.T) {
	p := portIP(t, udnWeb(ipamClaim("a", "web", "web.blue", "10.200.0.5/16")))
	if p != (Port{Network: "a/blue", Primary: true}) {
		t.Fatalf("want pending, got %+v", p)
	}
}

// --- address collisions (ruling M) ---

// collisionWorld is VMs web and thief in namespace a on a/blue, both giving
// 10.100.0.5 in the annotation and reported by their VMIs.
func collisionWorld(claims ...unstructured.Unstructured) map[string][]Port {
	ann := `{"default":{"ip_addresses":["10.128.2.15/23"],"role":"infrastructure-locked"},"a/blue":{"ip_addresses":["10.100.0.5/24"],"role":"primary"}}`
	web := launcher("a", "web", "virt-launcher-web-x", ann, t0, corev1.PodRunning)
	thief := launcher("a", "thief", "virt-launcher-thief-x", ann, t0, corev1.PodRunning)
	got := Workloads(nil, []unstructured.Unstructured{
		kvVM("a", "web", nil, true, ""),
		kvVM("a", "thief", nil, true, ""),
	}, vmisFor(web, thief), []corev1.Pod{web, thief}, map[string]PrimaryNetwork{"a": udnNet("a")}, claims)
	out := map[string][]Port{}
	for _, w := range got {
		out[w.Name] = w.Ports
	}
	return out
}

var (
	holds   = []Port{{Network: "a/blue", IP: "10.100.0.5", Primary: true}}
	pending = []Port{{Network: "a/blue", Primary: true}}
)

func TestWorkloads_OnlyTheClaimedVMGetsTheAddress(t *testing.T) {
	got := collisionWorld(ipamClaim("a", "web", "web.blue", "10.100.0.5/16"))
	if !reflect.DeepEqual(got["web"], holds) || !reflect.DeepEqual(got["thief"], pending) {
		t.Fatalf("got %+v", got)
	}
}

func TestWorkloads_SameAddressInTwoTrustedClaimsIsPending(t *testing.T) {
	got := collisionWorld(
		ipamClaim("a", "web", "web.default", "10.100.0.5/16"),
		ipamClaim("a", "thief", "thief.default", "10.100.0.5/16"))
	if !reflect.DeepEqual(got["web"], pending) || !reflect.DeepEqual(got["thief"], pending) {
		t.Fatalf("want both pending, got %+v", got)
	}
}

func TestWorkloads_IPAMClaimWithoutTheVMUIDIsIgnored(t *testing.T) {
	// Each claim names VM web but is not owned by the live VM web, so it does
	// not vouch and web is pending.
	wrongUID := ipamClaim("a", "web", "web.blue", "10.100.0.5/16")
	refs := wrongUID.GetOwnerReferences()
	refs[0].UID = "uid-of-a-deleted-vm"
	wrongUID.SetOwnerReferences(refs)

	wrongKind := ipamClaim("a", "web", "web.vmi", "10.100.0.5/16")
	refs = wrongKind.GetOwnerReferences()
	refs[0].Kind = "VirtualMachineInstance"
	wrongKind.SetOwnerReferences(refs)

	for name, c := range map[string]unstructured.Unstructured{"uid": wrongUID, "kind": wrongKind} {
		if p := portIP(t, udnWeb(c)); p != (Port{Network: "a/blue", Primary: true}) {
			t.Errorf("%s: want pending, got %+v", name, p)
		}
	}
}

// --- pending ports keep their network (ruling O) ---

func TestResolveGroups_PendingPortStaysInNetworksLimitedGroup(t *testing.T) {
	// web has no IPAMClaim, so it is pending on a/blue.
	vms := udnWeb()
	vms[0].Labels = map[string]string{"app": "web"}
	limit := func(nets ...string) func(*v1alpha1.WorkloadGroup) {
		return func(g *v1alpha1.WorkloadGroup) { g.Spec.Networks = nets }
	}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("bare", map[string]string{"app": "web"}, limit("blue")),
		group("other", map[string]string{"app": "web"}, limit("green")),
	}, vms)
	if m := got["bare"].Members; len(m) != 1 || m[0].Network != "a/blue" || !m[0].Pending || !m[0].Primary {
		t.Errorf("group bare: want web pending on a/blue, got %+v", m)
	}
	if m := got["other"].Members; len(m) != 0 {
		t.Errorf("group other: got %+v", m)
	}
}

// unknownWeb is VM web (app=web) whose namespace's primary network is unknown.
func unknownWeb() []Workload {
	pod := launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning)
	return Workloads(nil, []unstructured.Unstructured{kvVM("a", "web", map[string]string{"app": "web"}, true, "")},
		vmisFor(pod), []corev1.Pod{pod}, map[string]PrimaryNetwork{}, nil)
}

func TestResolveGroups_UnknownNetworkPendingPortMatchesEveryLimit(t *testing.T) {
	vms := unknownWeb()
	limit := func(nets ...string) func(*v1alpha1.WorkloadGroup) {
		return func(g *v1alpha1.WorkloadGroup) { g.Spec.Networks = nets }
	}
	got := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("pod", map[string]string{"app": "web"}, limit("default")),
		group("green", map[string]string{"app": "web"}, limit("green")),
		group("lan", map[string]string{"app": "web"}, limit("vlan250", "ns/blue")),
	}, vms)
	for _, name := range []string{"pod", "green", "lan"} {
		if m := got[name].Members; len(m) != 1 || !m[0].Pending || !m[0].Primary || m[0].Network != "" {
			t.Errorf("group %s: want web pending with no network, got %+v", name, m)
		}
	}
}

func TestCompile_PendingPortInNetworksLimitedGroupGetsDenyAll(t *testing.T) {
	limited := func(g *v1alpha1.WorkloadGroup) { g.Spec.Networks = []string{"blue"} }
	known := udnWeb()
	known[0].Labels = map[string]string{"app": "web"}
	unknown := unknownWeb()
	unknownLimited := func(g *v1alpha1.WorkloadGroup) { g.Spec.Networks = []string{"green"} }

	for name, c := range map[string]struct {
		vms   []Workload
		limit func(*v1alpha1.WorkloadGroup)
	}{"known network": {known, limited}, "unknown network": {unknown, unknownLimited}} {
		groups := ResolveGroups([]v1alpha1.WorkloadGroup{group("web", map[string]string{"app": "web"}, c.limit)}, c.vms)
		got := Compile([]v1alpha1.FirewallPolicy{
			rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"},
				allowRule("lan", "in", []v1alpha1.FWPeer{{CIDR: "10.100.0.0/16"}})),
			denyAll("default-deny", "web"),
		}, groups, c.vms)
		if len(got) != 1 || got[0].Object.GetKind() != "NetworkPolicy" {
			t.Errorf("%s: want one NetworkPolicy, got %+v", name, got)
			continue
		}
		if spec := specOf(t, got[0]); len(spec.PolicyTypes) != 2 || len(spec.Ingress) != 0 || len(spec.Egress) != 0 {
			t.Errorf("%s: want deny-all both ways, got %+v", name, spec)
		}
	}
}

func TestEmptyPeers_PendingPortOnKnownNetworkIsCounted(t *testing.T) {
	// web is pending on a/blue. The deny's peer group has nobody on a/blue, so
	// once web gets its address the rule would do nothing there: report it.
	vms := udnWeb()
	vms[0].Labels = map[string]string{"app": "web"}
	groups := ResolveGroups([]v1alpha1.WorkloadGroup{
		group("web", map[string]string{"app": "web"}),
		group("nobody", map[string]string{"app": "nobody"}),
	}, vms)
	deny := allowRule("block", "in", []v1alpha1.FWPeer{{Group: "nobody"}})
	deny.Action = "deny"
	got := EmptyPeers([]v1alpha1.FirewallPolicy{rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"}, deny)}, groups)
	if want := []string{"a/a/blue (primary)"}; !reflect.DeepEqual(got["app/block"], want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// --- trusted VPCVirtualMachine owner (ruling Q) ---

func TestWorkloads_ForgedVPCVMOwnerIsIgnored(t *testing.T) {
	db := vvm("a", "db", map[string]string{"tier": "db"}, [2]string{"vlan250", "10.0.0.9"})
	pod := func(vm string) corev1.Pod {
		return launcher("a", vm, "virt-launcher-"+vm+"-x", `{"default":{"ip_addresses":["10.128.2.30/23"],"role":"primary"}}`, t0, corev1.PodRunning)
	}
	// evil names db by name with a made-up UID.
	evil := kvVM("a", "evil", map[string]string{"app": "evil"}, true, "db")
	refs := evil.GetOwnerReferences()
	refs[0].UID = "made-up"
	evil.SetOwnerReferences(refs)
	// mimic names db with db's real UID, but db made a VM named "db", not "mimic".
	mimic := kvVM("a", "mimic", map[string]string{"app": "mimic"}, true, "db")

	for name, vm := range map[string]unstructured.Unstructured{"evil": evil, "mimic": mimic} {
		got := workloads([]v1alpha1.VPCVirtualMachine{db}, []unstructured.Unstructured{vm}, []corev1.Pod{pod(name)})
		if len(got) != 2 {
			t.Fatalf("%s: want db and a plain workload, got %+v", name, got)
		}
		for _, w := range got {
			switch w.Name {
			case "db":
				if len(w.Ports) != 1 || w.Ports[0].Primary {
					t.Errorf("%s: db must not gain a primary port, got %+v", name, w.Ports)
				}
			case name:
				if w.VMName != name || w.Labels["app"] != name || len(w.Ports) != 1 || !w.Ports[0].Primary {
					t.Errorf("%s: want a plain workload with its own labels, got %+v", name, w)
				}
			default:
				t.Errorf("unexpected workload %+v", w)
			}
		}
	}
}

// --- pod network from the running VMI (ruling R) ---

func TestWorkloads_VMIDecidesPodNetwork(t *testing.T) {
	pod := launcher("a", "web", "virt-launcher-web-x", podNetAnnotation, t0, corev1.PodRunning)
	noPod := []interface{}{map[string]interface{}{"name": "lan", "multus": map[string]interface{}{"networkName": "vlan250"}}}

	// The template lost its pod network, but the running VMI still has one.
	vm := kvVM("a", "web", nil, false, "")
	vmi := vmisFor(pod)
	got := Workloads(nil, []unstructured.Unstructured{vm}, vmi, []corev1.Pod{pod}, podNS, nil)
	if len(got) != 1 || len(got[0].Ports) != 1 || got[0].Ports[0].IP != "10.128.2.15" {
		t.Errorf("template edited: want the running VMI's pod network, got %+v", got)
	}

	// The template has a pod network, but the running VMI does not.
	vm = kvVM("a", "web", nil, true, "")
	vmi = vmisFor(pod)
	_ = unstructured.SetNestedSlice(vmi[0].Object, noPod, "spec", "networks")
	if got := Workloads(nil, []unstructured.Unstructured{vm}, vmi, []corev1.Pod{pod}, podNS, nil); len(got) != 0 {
		t.Errorf("VMI without a pod network: want no workload, got %+v", got)
	}

	// No VMI: the VM is stopped and is not a member, whatever its template says.
	if got := Workloads(nil, []unstructured.Unstructured{vm}, nil, []corev1.Pod{pod}, podNS, nil); len(got) != 0 {
		t.Errorf("no VMI: want no workload, got %+v", got)
	}
}

// --- a pending port is always closed (final review I1) ---

func TestCompile_PendingPortDeniedAllEvenWhenItsRulesHaveNoPeers(t *testing.T) {
	// bad is on the pod network of namespace b. web's peers on its own network
	// are empty: unknown (no namespace), or a/blue (bad is not there). A deny
	// naming bad would restrict nothing, but web must still be closed.
	badPod := launcher("b", "bad", "virt-launcher-bad-x", podNetAnnotation, t0, corev1.PodRunning)
	bad := Workloads(nil, []unstructured.Unstructured{kvVM("b", "bad", map[string]string{"app": "bad"}, true, "")},
		vmisFor(badPod), []corev1.Pod{badPod}, map[string]PrimaryNetwork{"b": {}}, nil)
	deny := allowRule("block", "in", []v1alpha1.FWPeer{{Group: "bad"}})
	deny.Action = "deny"

	known := udnWeb()
	known[0].Labels = map[string]string{"app": "web"}
	for name, web := range map[string][]Workload{"unknown network": unknownWeb(), "known network": known} {
		vms := append(append([]Workload(nil), web...), bad...)
		groups := ResolveGroups([]v1alpha1.WorkloadGroup{
			group("web", map[string]string{"app": "web"}),
			group("bad", map[string]string{"app": "bad"}),
		}, vms)
		got := Compile([]v1alpha1.FirewallPolicy{rulePolicy("app", v1alpha1.FWCategoryApplication, 1, []string{"web"}, deny)}, groups, vms)
		if len(got) != 1 || got[0].Object.GetNamespace() != "a" {
			t.Errorf("%s: want one deny-all object for web, got %+v", name, got)
			continue
		}
		if spec := specOf(t, got[0]); len(spec.PolicyTypes) != 2 || len(spec.Ingress) != 0 || len(spec.Egress) != 0 {
			t.Errorf("%s: want deny-all both ways, got %+v", name, spec)
		}
	}
}
