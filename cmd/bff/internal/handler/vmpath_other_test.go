package handler

import (
	"strings"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const mac2 = "fa:16:3e:00:00:02"

func TestL2VM_NoGatewayIsInternalOnly(t *testing.T) {
	vm, cl, v := gatewayFixture()
	cl.Gateways = nil
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	sameKinds(t, ip.Outbound, "internal")
	sameKinds(t, ip.Inbound, "internal")
	wantHop(t, ip.Outbound, "internal", "none", "internal only: no gateway serves this network")
	wantHop(t, ip.Inbound, "internal", "none", "internal only: no gateway serves this network")
	if ip.State == "broken" {
		t.Errorf("state = %q", ip.State)
	}
}

func TestNotManagedNetworkStopsAfterNetwork(t *testing.T) {
	vm, cl, v := localNetFixture()
	nw := cl.Networks["cudn/lan"]
	nw.Management, nw.SubnetID = ManagementNotManaged, ""
	cl.Networks["cudn/lan"] = nw
	v.VNIsByMAC = map[string]vpc.VNI{} // a found VPC interface adds a hop; see TestNotManagedVM_ShowsVPCInterfaceWhenFound
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	if len(ip.Outbound) != 3 {
		t.Fatalf("outbound = %+v", ip.Outbound)
	}
	wantHop(t, ip.Outbound, "vm", "ok", "running at 10.0.0.5")
	wantHop(t, ip.Outbound, "network", "ok", "not managed by this tool")
	if h := ip.Outbound[2]; h.State != "not-checked" || h.Reason != "not checked: this network is not managed by this tool" {
		t.Errorf("third hop = %+v", h)
	}
	if p.State == "broken" || ip.State == "broken" {
		t.Errorf("states = %q, %q", p.State, ip.State)
	}
}

func TestPodNetworkInterface(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = []VMInterface{{Name: "eth0", Pod: true}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	if len(ip.Outbound) != 1 {
		t.Fatalf("outbound = %+v", ip.Outbound)
	}
	h := ip.Outbound[0]
	if h.State != "not-checked" || h.Reason != "cluster pod network: traffic leaves through the cluster's own routing" {
		t.Errorf("hop = %+v", h)
	}
}

func TestTwoGatewaysOnOneNetworkAreNotChecked(t *testing.T) {
	vm, cl, v := gatewayFixture()
	second := cl.Gateways[0]
	second.Name = "gw0"
	cl.Gateways = append(cl.Gateways, second)
	p := BuildVMPath(vm, cl, v, nil)
	if len(p.Interfaces) != 2 {
		t.Fatalf("want one path per gateway, got %d", len(p.Interfaces))
	}
	const reason = "more than one gateway serves this network; the VM's own default route decides which one it uses"
	for i, want := range []string{"gw0", "gw1"} {
		ip := p.Interfaces[i]
		if ip.Interface != "nic0" {
			t.Errorf("interface = %q", ip.Interface)
		}
		h := hopOf(t, ip.Outbound, "gateway")
		if h.Name != want || h.State != "not-checked" || h.Reason != reason {
			t.Errorf("gateway hop = %+v, want name %s", h, want)
		}
		if ip.State == "broken" {
			t.Errorf("duplication made the path broken")
		}
	}
	if strings.Count(p.Summary, "nic0:") != 1 {
		t.Errorf("summary = %q, want one clause for nic0", p.Summary)
	}
}

func TestInternalRouterHasNoInternetRoute(t *testing.T) {
	vm, cl, v := gatewayFixture()
	*gw(cl) = GatewayInfo{Namespace: "demo", Name: "gw1", Phase: "Ready", PodReady: true, NetworkKeys: []string{"cudn/l2"}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "gateway", "ok", "gateway ready")
	wantHop(t, ip.Outbound, "exit", "none", "internal router only: no route to the internet")
	var none bool
	for _, h := range ip.Inbound {
		none = none || h.State == "none"
	}
	if !none {
		t.Errorf("inbound has no none hop: %+v", ip.Inbound)
	}
}

// twoIfaceFixture has eth0 on the managed LocalNet (public gateway exit, no
// floating IP) and eth1 on a Layer2 network that no gateway serves.
func twoIfaceFixture() (VMInfo, *ClusterSnapshot, *VPCSnapshot) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	vm.Interfaces = []VMInterface{
		{Name: "eth0", NetworkKey: "cudn/lan", IP: "10.0.0.5", MAC: testMAC},
		{Name: "eth1", NetworkKey: "cudn/l2", IP: "10.1.0.5", MAC: mac2},
	}
	cl.Networks["cudn/l2"] = NetworkInfo{Key: "cudn/l2", Name: "l2", Kind: "ClusterUserDefinedNetwork", Topology: "Layer2", Management: ManagementLayer2}
	return vm, cl, v
}

func TestVMStateIsBrokenIfAnyInterfaceIsBroken(t *testing.T) {
	vm, cl, v := twoIfaceFixture()
	vm.Interfaces[1] = VMInterface{Name: "eth1", NetworkKey: "cudn/lan", IP: "10.0.0.6", MAC: mac2}
	p := BuildVMPath(vm, cl, v, nil)
	if p.Interfaces[0].State != "ok" || p.Interfaces[1].State != "broken" {
		t.Fatalf("interface states = %q, %q", p.Interfaces[0].State, p.Interfaces[1].State)
	}
	if p.State != "broken" {
		t.Errorf("vm state = %q", p.State)
	}
	if !strings.Contains(p.Summary, "eth1: blocked") {
		t.Errorf("summary = %q", p.Summary)
	}
}

func TestNoInboundPathNeverMakesVMBroken(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	p := BuildVMPath(vm, cl, v, nil)
	if p.State != "ok" {
		t.Errorf("vm state = %q, want ok", p.State)
	}
	cl.Gateways = nil
	vm2, cl2, v2 := gatewayFixture()
	cl2.Gateways = nil
	if got := BuildVMPath(vm2, cl2, v2, nil); got.State == "broken" {
		t.Errorf("internal-only vm state = %q", got.State)
	}
}

func TestStoppedVMStateIsNone(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Running, vm.RunStrategy = false, "Halted"
	p := BuildVMPath(vm, cl, v, nil)
	if p.State != "none" {
		t.Errorf("vm state = %q, want none", p.State)
	}
}

func TestSummaryHasOneClausePerInterfaceInSpecOrder(t *testing.T) {
	vm, cl, v := twoIfaceFixture()
	p := BuildVMPath(vm, cl, v, nil)
	want := "eth0: reaches the internet through public gateway pgw-1; no inbound path. eth1: internal only."
	if p.Summary != want {
		t.Errorf("summary = %q\nwant      %q", p.Summary, want)
	}
}

func TestStoppedVMWithPodAndLocalNetInterfacesIsNone(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Running, vm.RunStrategy = false, "Halted"
	vm.Interfaces = []VMInterface{
		{Name: "eth0", Pod: true},
		{Name: "eth1", NetworkKey: "cudn/lan", IP: "10.0.0.5", MAC: testMAC},
	}
	p := BuildVMPath(vm, cl, v, nil)
	for _, ip := range p.Interfaces {
		if ip.State != "none" {
			t.Errorf("%s state = %q, want none", ip.Interface, ip.State)
		}
	}
	if p.State != "none" {
		t.Errorf("vm state = %q, want none", p.State)
	}
}

func TestTwoGatewaysSummaryDescribesTheWorstPath(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).Name = "gwa"
	second := cl.Gateways[0]
	second.Name = "gwb"
	second.DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	second.Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("allow", "tcp", i32(22), 10)}}
	cl.Gateways = append(cl.Gateways, second)
	p := BuildVMPath(vm, cl, v, nil)
	if p.State != "broken" {
		t.Errorf("vm state = %q, want broken", p.State)
	}
	if !strings.HasPrefix(p.Summary, "nic0: blocked, ") {
		t.Errorf("summary = %q, want the broken path", p.Summary)
	}
}

func TestSummaryClauseForBrokenNotCheckedAndStopped(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces[0].MAC = mac2 // no VNI for this MAC
	if got := BuildVMPath(vm, cl, v, nil).Summary; !strings.HasPrefix(got, "nic0: blocked, no VPC interface for this VM's MAC") {
		t.Errorf("broken summary = %q", got)
	}

	vm, cl, v = localNetFixture()
	if got := BuildVMPath(vm, cl, nil, nil).Summary; got != "nic0: not checked." {
		t.Errorf("not-checked summary = %q", got)
	}

	vm.Running, vm.RunStrategy = false, "Halted"
	if got := BuildVMPath(vm, cl, v, nil).Summary; got != "nic0: VM is stopped." {
		t.Errorf("stopped summary = %q", got)
	}
}

func TestRunningVMWithNoInterfacesIsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = nil
	p := BuildVMPath(vm, cl, v, nil)
	if p.State != "not-checked" || p.Summary != "no network interfaces" {
		t.Errorf("state = %q, summary = %q", p.State, p.Summary)
	}
}

func TestImplicitPodInterfaceVMIsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = []VMInterface{{Name: "default", Pod: true, IP: "172.23.1.50", MAC: "0a:58:ac:17:02:f3"}}
	p := BuildVMPath(vm, cl, v, nil)
	if p.State != "not-checked" {
		t.Errorf("state = %q, want not-checked", p.State)
	}
}

func TestRollup_WarningBeatsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture() // no floating IP, no public gateway: warning
	vm.Interfaces = append(vm.Interfaces, VMInterface{Name: "default", Pod: true})
	p := BuildVMPath(vm, cl, v, nil)
	if p.Interfaces[0].State != "warning" || p.Interfaces[1].State != "not-checked" {
		t.Fatalf("interface states = %q, %q", p.Interfaces[0].State, p.Interfaces[1].State)
	}
	if p.State != "warning" {
		t.Errorf("vm state = %q, want warning", p.State)
	}
}

func TestRollup_BrokenBeatsWarning(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = append(vm.Interfaces, VMInterface{Name: "nic1", NetworkKey: "cudn/lan", IP: "10.0.0.6", MAC: mac2})
	p := BuildVMPath(vm, cl, v, nil)
	if p.Interfaces[0].State != "warning" || p.Interfaces[1].State != "broken" {
		t.Fatalf("interface states = %q, %q", p.Interfaces[0].State, p.Interfaces[1].State)
	}
	if p.State != "broken" {
		t.Errorf("vm state = %q, want broken", p.State)
	}
}

func TestSummary_WarningClause(t *testing.T) {
	vm, cl, v := localNetFixture()
	got := BuildVMPath(vm, cl, v, nil).Summary
	want := "nic0: warning, no way out: no floating IP and the subnet has no public gateway."
	if got != want {
		t.Errorf("summary = %q\nwant      %q", got, want)
	}
}

// notManagedFixture turns the LocalNet fixture's network into one this tool
// does not manage; the VM's MAC still matches vni-one on sn-1.
func notManagedFixture() (VMInfo, *ClusterSnapshot, *VPCSnapshot) {
	vm, cl, v := localNetFixture()
	nw := cl.Networks["cudn/lan"]
	nw.Management, nw.SubnetID, nw.Topology = ManagementNotManaged, "", "Localnet"
	cl.Networks["cudn/lan"] = nw
	v.Subnets["sn-1"] = vpc.Subnet{ID: "sn-1", Name: "lan-subnet", CIDR: "10.0.0.0/24"}
	return vm, cl, v
}

func TestNotManagedVM_ShowsVPCInterfaceWhenFound(t *testing.T) {
	vm, cl, v := notManagedFixture()
	withFIP(v)
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	sameKinds(t, ip.Outbound, "vm", "network", "vni", "exit")
	h := ip.Outbound[2]
	const reason = "VPC interface vni-one on subnet lan-subnet; floating IP 149.81.0.10. Not checked: this network is not managed by this tool"
	if h.Kind != "vni" || h.Name != "vni-one" || h.State != "not-checked" || h.Reason != reason {
		t.Errorf("vni hop = %+v, want reason %q", h, reason)
	}

	v.FloatingIPs = nil
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "vni", "not-checked", "VPC interface vni-one on subnet lan-subnet. Not checked: this network is not managed by this tool")
}

func TestNotManagedVM_NoVNIFound(t *testing.T) {
	vm, cl, v := notManagedFixture()
	v.VNIsByMAC = map[string]vpc.VNI{}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	sameKinds(t, ip.Outbound, "vm", "network", "exit")
	sameKinds(t, ip.Inbound, "exit", "network", "vm")

	ip = onlyIface(t, BuildVMPath(vm, cl, nil, ErrVPCPending))
	sameKinds(t, ip.Outbound, "vm", "network", "exit")
}
