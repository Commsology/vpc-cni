package handler

import (
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func i32(n int32) *int32 { return &n }

// gatewayFixture is a running VM at 10.1.0.5 on a Layer2 network served by a
// ready gateway with a floating IP. The gateway uplink is on a LocalNet whose
// subnet has no public gateway; the uplink VNI's security group admits every
// protocol from the internet. Tests change the pieces they care about.
func gatewayFixture() (VMInfo, *ClusterSnapshot, *VPCSnapshot) {
	vm := VMInfo{
		Namespace: "demo", Name: "vm1", RunStrategy: "Always", Phase: "Running", Running: true,
		Interfaces: []VMInterface{{Name: "nic0", NetworkKey: "cudn/l2", IP: "10.1.0.5", MAC: testMAC}},
	}
	cl := &ClusterSnapshot{
		VMs: []VMInfo{vm},
		Networks: map[string]NetworkInfo{
			"cudn/l2":  {Key: "cudn/l2", Name: "l2", Kind: "ClusterUserDefinedNetwork", Topology: "Layer2", Management: ManagementLayer2},
			"cudn/lan": {Key: "cudn/lan", Name: "lan", Kind: "ClusterUserDefinedNetwork", Management: ManagementManaged, SubnetID: "sn-1"},
		},
		VNICRsByMAC: map[string]VNICRInfo{},
		Gateways: []GatewayInfo{{
			Namespace: "demo", Name: "gw1", Phase: "Ready", PodReady: true, HasUplink: true,
			UplinkNetworkKey: "cudn/lan", UplinkVNIID: "vni-up", UplinkAttached: true,
			FloatingIP: "149.81.0.20", NetworkKeys: []string{"cudn/l2"},
		}},
		Mode: "rovs",
	}
	v := &VPCSnapshot{
		Subnets:        map[string]vpc.Subnet{"sn-1": {ID: "sn-1", Name: "lan-subnet"}},
		PublicGateways: map[string]vpc.PublicGateway{"pgw-1": {ID: "pgw-1", Name: "pgw-1"}},
		SGRules: map[string][]vpc.SecurityGroupRule{
			"sg-up": {{Direction: "inbound", Protocol: "all"}},
		},
		SGNames: map[string]string{"sg-up": "uplink-sg"},
		VNIsByID: map[string]vpc.VNI{
			"vni-up": {ID: "vni-up", Name: "gw1-uplink", SubnetID: "sn-1", SecurityGroupIDs: []string{"sg-up"}},
		},
	}
	return vm, cl, v
}

func gw(cl *ClusterSnapshot) *GatewayInfo { return &cl.Gateways[0] }

func dnat(extPort, intPort int32) v1alpha1.DNATRule {
	return v1alpha1.DNATRule{ExternalPort: extPort, InternalAddress: "10.1.0.5", InternalPort: intPort, Protocol: "tcp"}
}

func fwRule(action string, proto string, port *int32, prio int32) v1alpha1.FirewallRule {
	return v1alpha1.FirewallRule{Name: "r", Action: action, Direction: "ingress", Protocol: proto, Port: port, Priority: prio}
}

func onlyEntry(t *testing.T, ip model.InterfacePath) model.InboundEntry {
	t.Helper()
	if len(ip.InboundEntries) != 1 {
		t.Fatalf("want 1 inbound entry, got %+v", ip.InboundEntries)
	}
	return ip.InboundEntries[0]
}

func wantEntry(t *testing.T, e model.InboundEntry, state, reason string) {
	t.Helper()
	if e.State != state || e.Reason != reason {
		t.Errorf("entry = {%s %q}, want {%s %q}", e.State, e.Reason, state, reason)
	}
}

func TestL2VM_GatewayWithFIPGoesOutThroughGatewayFIP(t *testing.T) {
	vm, cl, v := gatewayFixture()
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	sameKinds(t, ip.Outbound, "vm", "network", "gateway", "uplink", "exit", "internet")
	wantHop(t, ip.Outbound, "exit", "ok", "out through gateway floating IP 149.81.0.20")
	wantHop(t, ip.Outbound, "network", "ok", "Layer2 (no VPC side)")
	wantHop(t, ip.Outbound, "gateway", "ok", "gateway ready")
	wantHop(t, ip.Outbound, "uplink", "ok", "uplink VNI attached")
	wantHop(t, ip.Outbound, "internet", "ok", "")
	if h := hopOf(t, ip.Outbound, "gateway"); h.Link != "" {
		t.Errorf("gateway link = %q", h.Link)
	}
	if ip.State != "ok" || p.State != "ok" {
		t.Errorf("state = %q / %q, want ok", ip.State, p.State)
	}

	gw(cl).FloatingIP, gw(cl).PARCIDR = "", "150.0.0.0/30"
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "exit", "ok", "out through public address range 150.0.0.0/30")

	gw(cl).PARCIDR = ""
	v.Subnets["sn-1"] = vpc.Subnet{ID: "sn-1", PublicGatewayID: "pgw-1"}
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "exit", "ok", "out through the uplink subnet's public gateway pgw-1")
}

func TestL2VM_GatewayWithNoPublicAddressIsWarning(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).FloatingIP = ""
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "exit", "warning", "gateway has no public address and its uplink subnet has no public gateway")
	if ip.State != "warning" || p.State != "warning" {
		t.Errorf("state = %q / %q, want warning", ip.State, p.State)
	}
}

func TestL2VM_ExitNeedingVPCDataIsNotChecked(t *testing.T) {
	vm, cl, _ := gatewayFixture()
	gw(cl).FloatingIP = ""
	ip := onlyIface(t, BuildVMPath(vm, cl, nil, nil))
	wantHop(t, ip.Outbound, "exit", "not-checked", "VPC data unavailable")

	_, _, v := gatewayFixture()
	delete(v.Subnets, "sn-1")
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "exit", "not-checked", "subnet not found in VPC data")
}

func TestL2VM_GatewayFailedIsBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).Phase, gw(cl).PodReady = "Failed", false
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "gateway", "broken", "gateway is in phase Failed")
	if ip.State != "broken" {
		t.Errorf("state = %q, want broken", ip.State)
	}
	gw(cl).PodReady = true

	gw(cl).Phase = "Provisioning"
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "gateway", "not-checked", "gateway is still starting")
	if ip.State != "not-checked" {
		t.Errorf("state = %q, want not-checked", ip.State)
	}

	gw(cl).Phase, gw(cl).PodReady = "Ready", false
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "gateway", "broken", "router pod is not ready")
}

func TestL2VM_GatewayErrorWithReadyRouterIsNotChecked(t *testing.T) {
	for _, phase := range []string{"Error", "Failed"} {
		vm, cl, v := gatewayFixture()
		gw(cl).Phase = phase
		ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
		wantHop(t, ip.Outbound, "gateway", "not-checked", "gateway reports phase "+phase+", but its router pod is ready")
		if got := mapGatewayState(gw(cl), cl, v); got != "not-checked" {
			t.Errorf("%s: map gateway state = %q, want not-checked", phase, got)
		}
	}
}

func TestL2VM_UplinkSubnetBeingCreatedIsNotChecked(t *testing.T) {
	vm, cl, v := gatewayFixture()
	n := cl.Networks["cudn/lan"]
	n.SubnetID = ""
	cl.Networks["cudn/lan"] = n
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "uplink", "not-checked", "uplink subnet being created")
}

func TestL2VM_UplinkNotAttachedIsBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).UplinkAttached = false
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "uplink", "broken", "uplink VNI is not attached")
	if ip.State != "broken" {
		t.Errorf("state = %q, want broken", ip.State)
	}
}

func TestL2VM_RYOUplinkAttachmentIsNotJudged(t *testing.T) {
	vm, cl, v := gatewayFixture()
	cl.Mode = "unmanaged"
	gw(cl).UplinkAttached = false
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "uplink", "ok", "uplink VNI in place; attachment is not tracked on this cluster type")
	if ip.State != "ok" || p.State != "ok" {
		t.Errorf("state = %q / %q, want ok", ip.State, p.State)
	}
	if got := mapGatewayState(gw(cl), cl, v); got != "ok" {
		t.Errorf("map gateway state = %q, want ok", got)
	}
}

func TestL2VM_InternalRouterHasNoWayOutAndIsNotBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	*gw(cl) = GatewayInfo{Namespace: "demo", Name: "gw1", Phase: "Ready", PodReady: true, NetworkKeys: []string{"cudn/l2"}}
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "uplink", "none", "internal router only: no route to the internet")
	wantHop(t, ip.Outbound, "exit", "none", "internal router only: no route to the internet")
	if len(ip.InboundEntries) != 0 {
		t.Errorf("entries = %+v", ip.InboundEntries)
	}
	if ip.State != "ok" {
		t.Errorf("an internal router is not broken; state = %q", ip.State)
	}
}

func TestL2VM_DNATToVMListsEntry(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	sameKinds(t, ip.Inbound, "internet", "public-address", "uplink-security-group", "gateway-firewall", "gateway", "network", "vm")
	e := onlyEntry(t, ip)
	if e.Via != "149.81.0.20:443" || e.Protocol != "tcp" || e.Port != "443" {
		t.Errorf("entry = %+v", e)
	}
	wantEntry(t, e, "ok", "forwarded to 10.1.0.5:443")
	wantHop(t, ip.Inbound, "public-address", "ok", "floating IP 149.81.0.20")
}

func TestL2VM_DNATNamingOtherAddressIsIgnored(t *testing.T) {
	vm, cl, v := gatewayFixture()
	other := dnat(443, 443)
	other.InternalAddress = "10.1.0.9"
	gw(cl).DNAT = []v1alpha1.DNATRule{other}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	if len(ip.InboundEntries) != 0 {
		t.Errorf("entries = %+v", ip.InboundEntries)
	}
}

func TestL2VM_FirewallDropsForwardIsBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("allow", "tcp", i32(22), 10)}}
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 443 exists but the gateway firewall drops it")
	if ip.State != "broken" || p.State != "broken" {
		t.Errorf("state = %q / %q, want broken", ip.State, p.State)
	}
}

func TestL2VM_FirewallRulesApplyInPriorityOrder(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		fwRule("deny", "tcp", i32(443), 10), fwRule("allow", "tcp", i32(443), 20),
	}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 443 exists but the gateway firewall drops it")

	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		fwRule("deny", "tcp", i32(443), 20), fwRule("allow", "tcp", i32(443), 10),
	}}
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "ok", "forwarded to 10.1.0.5:443")
}

func TestL2VM_FirewallRuleMatching(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	allowAll := fwRule("allow", "any", nil, 10)
	allowAll.Destination = "10.1.0.0/24"
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{allowAll}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "ok", "forwarded to 10.1.0.5:443")

	allowAll.Destination = "10.2.0.0/24"
	gw(cl).Firewall.Rules = []v1alpha1.FirewallRule{allowAll}
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 443 exists but the gateway firewall drops it")

	egress := fwRule("allow", "any", nil, 10)
	egress.Direction = "egress"
	gw(cl).Firewall.Rules = []v1alpha1.FirewallRule{egress}
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 443 exists but the gateway firewall drops it")
}

func TestL2VM_FirewallEnabledWithNoRulesLetsAllThrough(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "ok", "forwarded to 10.1.0.5:443")
}

func TestL2VM_UplinkSecurityGroupBlocksForwardIsBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	v.SGRules["sg-up"] = []vpc.SecurityGroupRule{{Direction: "inbound", Protocol: "tcp", PortMin: i64(443), PortMax: i64(443)}}
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(8080, 80)}
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 8080 exists but the gateway's security group does not admit it from the internet")
	if ip.State != "broken" {
		t.Errorf("state = %q, want broken", ip.State)
	}

	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "ok", "forwarded to 10.1.0.5:443")
}

func TestL2VM_SDKWildcardProtocolsAdmitForwards(t *testing.T) {
	for _, proto := range []string{"any", "icmp_tcp_udp"} {
		vm, cl, v := gatewayFixture()
		v.SGRules["sg-up"] = []vpc.SecurityGroupRule{{Direction: "inbound", Protocol: proto, Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}}
		gw(cl).DNAT = []v1alpha1.DNATRule{dnat(8080, 80)}
		p := BuildVMPath(vm, cl, v, nil)
		ip := onlyIface(t, p)
		wantEntry(t, onlyEntry(t, ip), "ok", "forwarded to 10.1.0.5:80")
		if ip.State != "ok" {
			t.Errorf("%s: state = %q, want ok", proto, ip.State)
		}
	}
}

func TestL2VM_UplinkSecurityGroupIsCheckedBeforeFirewall(t *testing.T) {
	vm, cl, v := gatewayFixture()
	v.SGRules["sg-up"] = nil
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(8080, 80)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("allow", "tcp", i32(22), 10)}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 8080 exists but the gateway's security group does not admit it from the internet")
}

func TestL2VM_ForwardWithoutVPCDataIsNotChecked(t *testing.T) {
	vm, cl, _ := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	ip := onlyIface(t, BuildVMPath(vm, cl, nil, nil))
	wantEntry(t, onlyEntry(t, ip), "not-checked", "VPC data unavailable")
}

func TestL2VM_NoDNATHasNoInboundPath(t *testing.T) {
	vm, cl, v := gatewayFixture()
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	sameKinds(t, ip.Inbound, "internet", "public-address")
	wantHop(t, ip.Inbound, "public-address", "none", "no inbound path")
	if p.State != "ok" {
		t.Errorf("a VM with no inbound path is not broken; state = %q", p.State)
	}
}

func TestL2VM_StoppedVMIsNone(t *testing.T) {
	vm, cl, v := gatewayFixture()
	vm.Running, vm.RunStrategy = false, "Halted"
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	if ip.State != "none" {
		t.Errorf("state = %q, want none", ip.State)
	}
}

func TestL2VM_GatewayAndNetworkHopsHaveNoLink(t *testing.T) {
	vm, cl, v := gatewayFixture()
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	for _, k := range []string{"network", "gateway"} {
		if h := hopOf(t, ip.Outbound, k); h.Link != "" {
			t.Errorf("%s link = %q, want empty", k, h.Link)
		}
	}
}

func TestL2VM_FirewallRuleWithPrivateSourceDoesNotMatchInternet(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	r := fwRule("allow", "tcp", i32(443), 10)
	r.Source = "10.0.0.0/8"
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{r}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 443 exists but the gateway firewall drops it")
}

func TestL2VM_FirewallReasonNamesInternalPortWhenPortsDiffer(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(8443, 443)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("allow", "tcp", i32(22), 10)}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantEntry(t, onlyEntry(t, ip), "broken", "port-forward to port 8443 (internal port 443) exists but the gateway firewall drops it")
}

func TestL2VM_UplinkNetworkWithSubnetErrorIsBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	n := cl.Networks["cudn/lan"]
	n.SubnetError = "CIDR overlaps with existing subnet"
	cl.Networks["cudn/lan"] = n
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "uplink", "broken", "CIDR overlaps with existing subnet")
}

func TestL2VM_UplinkNetworkMissingIsBroken(t *testing.T) {
	vm, cl, v := gatewayFixture()
	delete(cl.Networks, "cudn/lan")
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "uplink", "broken", "uplink network not found")
}

func TestL2VM_VPCDataLoadingIsNotCheckedNeverBroken(t *testing.T) {
	vm, cl, _ := gatewayFixture()
	gw(cl).FloatingIP = ""
	gw(cl).PARCIDR = "150.0.0.0/30"
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443)}
	p := BuildVMPath(vm, cl, nil, ErrVPCPending)
	ip := onlyIface(t, p)
	wantHop(t, ip.Inbound, "uplink-security-group", "not-checked", "VPC data loading")
	wantEntry(t, onlyEntry(t, ip), "not-checked", "VPC data loading")

	gw(cl).PARCIDR = ""
	p = BuildVMPath(vm, cl, nil, ErrVPCPending)
	ip = onlyIface(t, p)
	wantHop(t, ip.Outbound, "exit", "not-checked", "VPC data loading")
	if !p.VPCPending || p.VPCError != "" || p.State == "broken" {
		t.Errorf("pending = %v, error = %q, state = %q", p.VPCPending, p.VPCError, p.State)
	}
}
