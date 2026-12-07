package handler

import (
	"testing"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

func lines(vm VMInfo, cl *ClusterSnapshot, v *VPCSnapshot, vpcErr error) (model.MapVMLine, model.MapVMLine) {
	return vmLines(BuildVMPath(vm, cl, v, vpcErr), vm)
}

func wantLine(t *testing.T, which string, got model.MapVMLine, state, text string) {
	t.Helper()
	if got.State != state || got.Text != text {
		t.Errorf("%s = {%s %q}, want {%s %q}", which, got.State, got.Text, state, text)
	}
}

func internetRule(port int64) vpc.SecurityGroupRule {
	return vpc.SecurityGroupRule{Direction: "inbound", Protocol: "tcp", PortMin: i64(port), PortMax: i64(port), Remote: vpc.SecurityGroupRuleRemote{CIDRBlock: "0.0.0.0/0"}}
}

func TestVMLines_FIPExit(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "ok", "floating IP 149.81.0.10")
}

func TestVMLines_PGWExit(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "ok", "public gateway pgw-1")
}

func TestVMLines_GatewayExit(t *testing.T) {
	vm, cl, v := gatewayFixture()
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "ok", "gateway floating IP 149.81.0.20")
}

func TestVMLines_NoWayOutIsWarning(t *testing.T) {
	vm, cl, v := localNetFixture()
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "warning", "no way out: no floating IP and the subnet has no public gateway")
}

func TestVMLines_BlockedBeatsWarning(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = append(vm.Interfaces, VMInterface{Name: "nic1", NetworkKey: "cudn/lan", IP: "10.0.0.6", MAC: mac2})
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "broken", "no VPC interface for this VM's MAC; the VPC drops its traffic. Create the VM through VPCVirtualMachine.")
}

func TestVMLines_InboundBlockedPort(t *testing.T) {
	vm, cl, v := gatewayFixture()
	v.SGRules["sg-up"] = []vpc.SecurityGroupRule{internetRule(443), internetRule(8443)}
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(443, 443), dnat(8080, 80), dnat(8443, 8443)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{
		fwRule("allow", "tcp", i32(443), 10), fwRule("allow", "tcp", i32(80), 20),
	}}
	_, in := lines(vm, cl, v, nil)
	wantLine(t, "in", in, "broken", "tcp 8080 blocked: gateway security group +1 more")
}

func TestVMLines_InboundBlockedByFirewall(t *testing.T) {
	vm, cl, v := gatewayFixture()
	gw(cl).DNAT = []v1alpha1.DNATRule{dnat(8443, 8443)}
	gw(cl).Firewall = &v1alpha1.GatewayFirewall{Enabled: true, Rules: []v1alpha1.FirewallRule{fwRule("allow", "tcp", i32(443), 10)}}
	_, in := lines(vm, cl, v, nil)
	wantLine(t, "in", in, "broken", "tcp 8443 blocked: gateway firewall")
}

func TestVMLines_InboundBrokenHopWithoutEntry(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	_, in := lines(vm, cl, v, nil)
	wantLine(t, "in", in, "broken", "floating IP present but no security group rule admits internet traffic")
}

func TestVMLines_InboundAllowedPorts(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{internetRule(443), internetRule(80), internetRule(22)}
	_, in := lines(vm, cl, v, nil)
	wantLine(t, "in", in, "ok", "tcp 443 via 149.81.0.10, tcp 80 via 149.81.0.10 +1 more")
}

func TestVMLines_NoInbound(t *testing.T) {
	vm, cl, v := localNetFixture()
	withPGW(v)
	_, in := lines(vm, cl, v, nil)
	wantLine(t, "in", in, "none", "no inbound path")
}

func TestVMLines_PodOnly(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = []VMInterface{{Name: "eth0", Pod: true}}
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "not-checked", "cluster network (not checked)")
	wantLine(t, "in", in, "not-checked", "not checked")
}

func TestVMLines_PodPlusLocalNet(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{internetRule(443)}
	vm.Interfaces = append([]VMInterface{{Name: "eth0", Pod: true}}, vm.Interfaces...)
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "ok", "floating IP 149.81.0.10")
	wantLine(t, "in", in, "ok", "tcp 443 via 149.81.0.10")
}

func TestVMLines_PodPlusInternalOnly(t *testing.T) {
	vm, cl, v := gatewayFixture()
	cl.Gateways = nil
	vm.Interfaces = append([]VMInterface{{Name: "eth0", Pod: true}}, vm.Interfaces...)
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "none", "internal only")
	wantLine(t, "in", in, "none", "no inbound path")
}

func TestVMLines_Stopped(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Running, vm.RunStrategy, vm.Phase = false, "Halted", ""
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "none", "stopped")
	wantLine(t, "in", in, "none", "stopped")
}

func TestVMLines_Starting(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Running, vm.PrintableStatus, vm.Phase, vm.HasVMI = false, "Starting", "Scheduling", true
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "not-checked", "starting")
	wantLine(t, "in", in, "not-checked", "starting")
}

func TestVMLines_VPCPendingIsNotChecked(t *testing.T) {
	vm, cl, _ := localNetFixture()
	out, in := lines(vm, cl, nil, ErrVPCPending)
	wantLine(t, "out", out, "not-checked", "VPC data loading")
	wantLine(t, "in", in, "not-checked", "VPC data loading")
}

func TestVMLines_InternalOnly(t *testing.T) {
	vm, cl, v := gatewayFixture()
	cl.Gateways = nil
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "none", "internal only")
	wantLine(t, "in", in, "none", "no inbound path")
}

func TestVMLines_OutOKExitWithNotCheckedHopIsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	vni := v.VNIsByMAC[testMAC]
	vni.Status = "pending"
	v.VNIsByMAC[testMAC] = vni
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "not-checked", "floating IP 149.81.0.10")
}

func TestVMLines_InAllowedEntriesWithNotCheckedHopIsNotChecked(t *testing.T) {
	vm, cl, v := localNetFixture()
	withFIP(v)
	vni := v.VNIsByMAC[testMAC]
	vni.EnableInfrastructureNat = false
	v.VNIsByMAC[testMAC] = vni
	v.SGRules["sg-1"] = []vpc.SecurityGroupRule{internetRule(443)}
	_, in := lines(vm, cl, v, nil)
	wantLine(t, "in", in, "not-checked", "tcp 443 via 149.81.0.10")
}

func TestVMLines_TwoGatewaysOKExitIsNotChecked(t *testing.T) {
	vm, cl, v := gatewayFixture()
	second := cl.Gateways[0]
	second.Name = "gw0"
	cl.Gateways = append(cl.Gateways, second)
	out, _ := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "not-checked", "gateway floating IP 149.81.0.20")
}

func TestVMLines_NotManagedUsesShortText(t *testing.T) {
	vm, cl, v := notManagedFixture()
	withFIP(v)
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "not-checked", "not checked: this network is not managed by this tool")
	wantLine(t, "in", in, "not-checked", "not checked: this network is not managed by this tool")
}

func TestVMLines_RunningVMWithNoInterfaces(t *testing.T) {
	vm, cl, v := localNetFixture()
	vm.Interfaces = nil
	out, in := lines(vm, cl, v, nil)
	wantLine(t, "out", out, "not-checked", "no network interfaces")
	wantLine(t, "in", in, "not-checked", "no network interfaces")

	vm.Running, vm.RunStrategy, vm.Phase = false, "Halted", ""
	out, in = lines(vm, cl, v, nil)
	wantLine(t, "out", out, "none", "stopped")
	wantLine(t, "in", in, "none", "stopped")
}
