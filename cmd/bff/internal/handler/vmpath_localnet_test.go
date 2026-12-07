package handler

import (
	"errors"
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const testMAC = "fa:16:3e:00:00:01"

func i64(n int64) *int64 { return &n }

// localNetFixture is a running VM with one interface on a managed LocalNet
// network, a matching VNI, and a subnet with no public gateway. Tests change
// the pieces they care about.
func localNetFixture() (VMInfo, *ClusterSnapshot, *VPCSnapshot) {
	vm := VMInfo{
		Namespace: "demo", Name: "vm1", RunStrategy: "Always", Phase: "Running", Running: true,
		Interfaces: []VMInterface{{Name: "nic0", NetworkKey: "cudn/lan", IP: "10.0.0.5", MAC: testMAC}},
	}
	cl := &ClusterSnapshot{
		VMs: []VMInfo{vm},
		Networks: map[string]NetworkInfo{
			"cudn/lan": {Key: "cudn/lan", Name: "lan", Kind: "ClusterUserDefinedNetwork", Management: ManagementManaged, SubnetID: "sn-1"},
		},
		VNICRsByMAC: map[string]VNICRInfo{},
		Mode:        "rovs",
	}
	v := &VPCSnapshot{
		Subnets:        map[string]vpc.Subnet{"sn-1": {ID: "sn-1", Name: "lan-subnet"}},
		PublicGateways: map[string]vpc.PublicGateway{"pgw-1": {ID: "pgw-1", Name: "pgw-1"}},
		SGRules:        map[string][]vpc.SecurityGroupRule{},
		SGNames:        map[string]string{"sg-1": "web"},
		VNIsByMAC: map[string]vpc.VNI{testMAC: {
			ID: "vni-1", Name: "vni-one", MACAddress: testMAC, SubnetID: "sn-1", Status: "stable",
			EnableInfrastructureNat: true, SecurityGroupIDs: []string{"sg-1"},
		}},
	}
	return vm, cl, v
}

func withFIP(v *VPCSnapshot) {
	v.FloatingIPs = []vpc.FloatingIP{{ID: "fip-1", Name: "fip", Address: "149.81.0.10", Target: "vni-1"}}
}

func withPGW(v *VPCSnapshot) {
	v.Subnets["sn-1"] = vpc.Subnet{ID: "sn-1", Name: "lan-subnet", PublicGatewayID: "pgw-1"}
}

func onlyIface(t *testing.T, p model.VMPath) model.InterfacePath {
	t.Helper()
	if len(p.Interfaces) != 1 {
		t.Fatalf("want 1 interface, got %d", len(p.Interfaces))
	}
	return p.Interfaces[0]
}

func hopOf(t *testing.T, hops []model.Hop, kind string) model.Hop {
	t.Helper()
	for _, h := range hops {
		if h.Kind == kind {
			return h
		}
	}
	t.Fatalf("no %q hop in %+v", kind, hops)
	return model.Hop{}
}

func wantHop(t *testing.T, hops []model.Hop, kind, state, reason string) {
	t.Helper()
	h := hopOf(t, hops, kind)
	if h.State != state || h.Reason != reason {
		t.Errorf("%s hop = {%s %q}, want {%s %q}", kind, h.State, h.Reason, state, reason)
	}
}

func kinds(hops []model.Hop) []string {
	var out []string
	for _, h := range hops {
		out = append(out, h.Kind)
	}
	return out
}

func sameKinds(t *testing.T, hops []model.Hop, want ...string) {
	t.Helper()
	got := kinds(hops)
	if len(got) != len(want) {
		t.Fatalf("hop kinds = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("hop kinds = %v, want %v", got, want)
		}
	}
}

func TestLocalNetVM_WithFIPGoesOutThroughFIP(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	withPGW(v)
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	sameKinds(t, ip.Outbound, "vm", "network", "vni", "exit", "internet")
	wantHop(t, ip.Outbound, "exit", "ok", "out through floating IP 149.81.0.10")
	if ip.NetworkKey != "cudn/lan" || ip.NetworkName != "lan" || ip.Management != ManagementManaged {
		t.Errorf("interface network fields wrong: %+v", ip)
	}
	if h := hopOf(t, ip.Outbound, "vm"); h.Link != "/k8s/ns/demo/kubevirt.io~v1~VirtualMachine/vm1" {
		t.Errorf("vm link = %q", h.Link)
	}
	if h := hopOf(t, ip.Outbound, "network"); h.Link != "" {
		t.Errorf("network link = %q", h.Link)
	}
}

func TestLocalNetVM_NoFIPWithPGWGoesOutThroughPGW(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "exit", "ok", "out through public gateway pgw-1")
	if ip.State != "ok" {
		t.Errorf("interface state = %q, want ok", ip.State)
	}
}

func TestLocalNetVM_NoFIPNoPGWIsWarningAtExit(t *testing.T) {
	vm, cl, v := localNetFixture()
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "exit", "warning", "no way out: no floating IP and the subnet has no public gateway")
	if p.State != "warning" || ip.State != "warning" {
		t.Errorf("states = %q/%q, want warning", p.State, ip.State)
	}
}

func TestLocalNetVM_NoMatchingVNIIsBroken(t *testing.T) {
	vm, cl, v := localNetFixture()
	v.VNIsByMAC = map[string]vpc.VNI{}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "vni", "broken", "no VPC interface for this VM's MAC; the VPC drops its traffic. Create the VM through VPCVirtualMachine.")
}

func TestLocalNetVM_InterfaceWithoutMACIsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces[0].MAC = ""
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "vni", "not-checked", "interface has no MAC yet")
}

func TestLocalNetVM_SubnetErrorIsBrokenAtNetwork(t *testing.T) {
	vm, cl, v := localNetFixture()
	n := cl.Networks["cudn/lan"]
	n.SubnetError = "CIDR overlaps with existing subnet"
	cl.Networks["cudn/lan"] = n
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "network", "broken", "CIDR overlaps with existing subnet")
}

func TestLocalNetVM_NoFIPHasNoInboundPath(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	sameKinds(t, ip.Inbound, "internet", "floating-ip")
	wantHop(t, ip.Inbound, "floating-ip", "none", "no inbound path")
	if p.State != "ok" {
		t.Errorf("a VM with no inbound path is not broken; state = %q", p.State)
	}
}

func TestLocalNetVM_FIPWithInternetRuleListsPorts(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	withPGW(v)
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{
		{Direction: "inbound", Protocol: "tcp", PortMin: i64(443), PortMax: i64(443), Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}},
		{Direction: "inbound", Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), Remote: vpc.SecurityGroupRuleRemote{SecurityGroupID: "sg-x"}},
		{Direction: "outbound", Protocol: "all", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}},
	}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	sameKinds(t, ip.Inbound, "internet", "floating-ip", "security-group", "vni", "vm")
	wantHop(t, ip.Inbound, "floating-ip", "ok", "floating IP 149.81.0.10")
	wantHop(t, ip.Inbound, "security-group", "ok", "allows tcp 443 from the internet; other inbound sources: sg-x")
	if len(ip.InboundEntries) != 1 || ip.InboundEntries[0].Protocol != "tcp" || ip.InboundEntries[0].Port != "443" || ip.InboundEntries[0].Via != "floating IP 149.81.0.10" {
		t.Errorf("inbound entries = %+v", ip.InboundEntries)
	}
}

func TestLocalNetVM_FIPWithNoInternetRuleIsBroken(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	withPGW(v)
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{
		{Direction: "inbound", Protocol: "tcp", PortMin: i64(22), PortMax: i64(22), Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "10.0.0.0/8"}},
	}
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantHop(t, ip.Inbound, "security-group", "broken", "floating IP present but no security group rule admits internet traffic")
	if p.State != "broken" {
		t.Errorf("state = %q, want broken", p.State)
	}
}

func TestLocalNetVM_SDKWildcardProtocolsReadAsAllTraffic(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	withPGW(v)
	internet := vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{{Direction: "inbound", Protocol: "any", Remote: internet}}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Inbound, "security-group", "ok", "allows all traffic from the internet")
	if len(ip.InboundEntries) != 1 || ip.InboundEntries[0].Protocol != "all" {
		t.Errorf("inbound entries = %+v", ip.InboundEntries)
	}

	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{{Direction: "inbound", Protocol: "icmp_tcp_udp", Remote: internet}}
	ip = onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Inbound, "security-group", "ok", "allows icmp, tcp and udp from the internet")
}

func TestLocalNetVM_NetworkHopNamesTheSubnetACLAsNotEvaluated(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	sn := v.Subnets["sn-1"]
	sn.NetworkACLName = "lan-acl"
	v.Subnets["sn-1"] = sn
	p := BuildVMPath(vm, cl, v, nil)
	wantHop(t, onlyIface(t, p).Outbound, "network", "ok", "subnet sn-1; network ACL lan-acl not evaluated")
	if p.State != "ok" {
		t.Errorf("state = %q, want ok: an ACL that is not evaluated must not lower the state", p.State)
	}

	ip := onlyIface(t, BuildVMPath(vm, cl, nil, errors.New("vpc down")))
	wantHop(t, ip.Outbound, "network", "ok", "subnet sn-1")
}

func TestLocalNetVM_VNIOnAnotherSubnetIsBroken(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	vni := v.VNIsByMAC[testMAC]
	vni.SubnetID = "sn-other"
	v.VNIsByMAC[testMAC] = vni
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "vni", "broken", "the VPC interface for this MAC is on another subnet, not this network's; the VPC drops its traffic")
}

func TestLocalNetVM_VNILifecycleStateIsChecked(t *testing.T) {
	for _, c := range []struct{ status, state, reason string }{
		{"failed", "broken", "VPC interface is in state failed"},
		{"suspended", "broken", "VPC interface is in state suspended"},
		{"pending", "not-checked", "VPC interface is pending"},
		{"updating", "not-checked", "VPC interface is updating"},
	} {
		vm, cl, v := localNetFixture()
		withPGW(v)
		vni := v.VNIsByMAC[testMAC]
		vni.Status = c.status
		v.VNIsByMAC[testMAC] = vni
		ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
		wantHop(t, ip.Outbound, "vni", c.state, c.reason)
	}
}

func TestLocalNetVM_FIPWithInfrastructureNATOffIsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	vni := v.VNIsByMAC[testMAC]
	vni.EnableInfrastructureNat = false
	v.VNIsByMAC[testMAC] = vni
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{{Direction: "inbound", Protocol: "any", Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}}
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	const reason = "floating IP 149.81.0.10 with infrastructure NAT off: the guest must hold the public address itself; not checked"
	wantHop(t, ip.Outbound, "exit", "not-checked", reason)
	wantHop(t, ip.Inbound, "floating-ip", "not-checked", reason)
	if p.State != "not-checked" {
		t.Errorf("state = %q, want not-checked", p.State)
	}
}

func TestLocalNetVM_VNICRNotAttachedIsBroken(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	cl.VNICRsByMAC[testMAC] = VNICRInfo{Namespace: "demo", Name: "vni-one", Attached: false, SyncStatus: "Synced"}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "vni", "broken", "VNI is not attached to the cluster")
}

func TestLocalNetVM_RYOJudgesVNICRBySyncStatus(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	cl.Mode = "unmanaged"
	for _, c := range []struct{ sync, state, reason string }{
		{"Synced", "ok", "VNI synced"},
		{"Pending", "not-checked", "VNI is being set up"},
		{"", "not-checked", "VNI is being set up"},
		{"Failed", "broken", "the operator could not sync this VNI with the VPC"},
	} {
		cl.VNICRsByMAC[testMAC] = VNICRInfo{Namespace: "demo", Name: "vni-one", Attached: false, SyncStatus: c.sync}
		ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
		wantHop(t, ip.Outbound, "vni", c.state, c.reason)
	}
}

func TestLocalNetVM_VNIWithoutCRIsOK(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "vni", "ok", "attachment not checked: VNI not managed by this tool")
}

func TestLocalNetVM_VPCDataUnavailableIsNotChecked(t *testing.T) {
	vm, cl, _ := localNetFixture()
	p := BuildVMPath(vm, cl, nil, errors.New("vpc down"))
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "vni", "not-checked", "VPC data unavailable")
	wantHop(t, ip.Outbound, "exit", "not-checked", "VPC data unavailable")
	wantHop(t, ip.Inbound, "floating-ip", "not-checked", "VPC data unavailable")
	wantHop(t, ip.Inbound, "security-group", "not-checked", "VPC data unavailable")
	if p.VPCError != "VPC data unavailable" {
		t.Errorf("VPCError = %q", p.VPCError)
	}
	if p.State != "ok" && p.State != "not-checked" {
		t.Errorf("state = %q", p.State)
	}
}

func TestLocalNetVM_StoppedVMIsNone(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.RunStrategy, vm.Running, vm.Phase = "Halted", false, ""
	vm.Interfaces[0].MAC, vm.Interfaces[0].IP = "", ""
	p := BuildVMPath(vm, cl, v, nil)
	wantHop(t, onlyIface(t, p).Outbound, "vm", "none", "VM is stopped")
	if p.State != "none" {
		t.Errorf("state = %q, want none", p.State)
	}

	vm.RunStrategy = "Always"
	p = BuildVMPath(vm, cl, v, nil)
	wantHop(t, onlyIface(t, p).Outbound, "vm", "broken", "VM is not running")
	if p.State != "broken" {
		t.Errorf("state = %q, want broken", p.State)
	}
}

func TestLocalNetVM_RunStateDecidesTheVMHop(t *testing.T) {
	cases := []struct {
		name, strategy, status, vmiPhase string
		hasVMI                           bool
		state, reason                    string
	}{
		{"stopped under Always", "Always", "Stopped", "", false, "none", "VM is stopped"},
		{"stopping", "Always", "Stopping", "Running", true, "none", "VM is stopped"},
		{"halted", "Halted", "", "", false, "none", "VM is stopped"},
		{"manual with no VMI", "Manual", "", "", false, "none", "VM is stopped"},
		{"starting", "Always", "Starting", "Scheduling", true, "not-checked", "VM is starting"},
		{"provisioning a disk", "Always", "Provisioning", "", false, "not-checked", "VM is starting"},
		{"waiting for volume binding", "Always", "WaitingForVolumeBinding", "", false, "not-checked", "VM is starting"},
		{"migrating", "Always", "Migrating", "Scheduled", true, "not-checked", "VM is starting"},
		{"VMI pending, no status yet", "Always", "", "Pending", true, "not-checked", "VM is starting"},
		{"crash loop", "Always", "CrashLoopBackOff", "", false, "broken", "VM is in status CrashLoopBackOff"},
		{"unschedulable", "Always", "ErrorUnschedulable", "Pending", true, "broken", "VM is in status ErrorUnschedulable"},
		{"image pull", "Always", "ErrImagePull", "", false, "broken", "VM is in status ErrImagePull"},
		{"VMI failed", "Always", "", "Failed", true, "broken", "VM is in status Failed"},
		{"Always with no VMI and no status", "Always", "", "", false, "broken", "VM is not running"},
		{"unknown status with a VMI", "Always", "Unknown", "Running", true, "not-checked", "VM is in status Unknown"},
	}
	for _, c := range cases {
		vm, cl, v := localNetFixture()
		vm.Running, vm.RunStrategy, vm.PrintableStatus, vm.Phase, vm.HasVMI = false, c.strategy, c.status, c.vmiPhase, c.hasVMI
		p := BuildVMPath(vm, cl, v, nil)
		h := hopOf(t, onlyIface(t, p).Outbound, "vm")
		if h.State != c.state || h.Reason != c.reason {
			t.Errorf("%s: vm hop = {%s %q}, want {%s %q}", c.name, h.State, h.Reason, c.state, c.reason)
		}
		if c.state == "none" && p.State != "none" {
			t.Errorf("%s: VM state = %q, want none", c.name, p.State)
		}
	}
}

func TestLocalNetVM_PodInterfaceDoesNotCrash(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = append(vm.Interfaces, VMInterface{Name: "default", Pod: true})
	p := BuildVMPath(vm, cl, v, nil)
	if len(p.Interfaces) != 2 || p.Interfaces[1].State != "not-checked" {
		t.Errorf("pod interface = %+v", p.Interfaces)
	}
}

func TestContainsPublicAddresses(t *testing.T) {
	cases := map[string]bool{
		"": true, "0.0.0.0/0": true, "8.8.8.0/24": true, "10.1.0.0/16": false, "172.16.0.0/12": false,
		"192.168.1.0/24": false, "100.64.0.0/10": false, "161.26.0.0/16": false, "166.9.0.0/16": false,
		"11.0.0.0/8": true, "10.0.0.0/7": true,
	}
	for cidr, want := range cases {
		if got := containsPublicAddresses(cidr); got != want {
			t.Errorf("containsPublicAddresses(%q) = %v, want %v", cidr, got, want)
		}
	}
}

func TestLocalNetVM_HaltedVMWithVNIButNoExitIsNone(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.RunStrategy, vm.Running, vm.Phase = "Halted", false, ""
	p := BuildVMPath(vm, cl, v, nil)
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "vm", "none", "VM is stopped")
	if ip.State != "none" || p.State != "none" {
		t.Errorf("states = %q/%q, want none/none", ip.State, p.State)
	}
}

func TestLocalNetVM_MissingSubnetIsNotCheckedAtExit(t *testing.T) {
	vm, cl, v := localNetFixture()
	v.Subnets = map[string]vpc.Subnet{}
	ip := onlyIface(t, BuildVMPath(vm, cl, v, nil))
	wantHop(t, ip.Outbound, "exit", "not-checked", "subnet not found in VPC data")
}

func TestLocalNetVM_VPCDataLoadingIsNotCheckedNeverBroken(t *testing.T) {
	vm, cl, _ := localNetFixture()
	p := BuildVMPath(vm, cl, nil, ErrVPCPending)
	ip := onlyIface(t, p)
	wantHop(t, ip.Outbound, "vni", "not-checked", "VPC data loading")
	wantHop(t, ip.Outbound, "exit", "not-checked", "VPC data loading")
	wantHop(t, ip.Inbound, "floating-ip", "not-checked", "VPC data loading")
	wantHop(t, ip.Inbound, "security-group", "not-checked", "VPC data loading")
	if !p.VPCPending || p.VPCError != "" {
		t.Errorf("VPCPending = %v, VPCError = %q; want pending and no error", p.VPCPending, p.VPCError)
	}
	for _, h := range append(ip.Outbound, ip.Inbound...) {
		if h.State == "broken" {
			t.Errorf("hop %s is broken while VPC data loads", h.Kind)
		}
	}
	if p.State == "broken" {
		t.Errorf("state = broken while VPC data loads")
	}
}
