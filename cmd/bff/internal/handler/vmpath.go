package handler

import (
	"errors"
	"fmt"
	"net"
	"sort"
	"strings"
	"time"

	"github.com/IBM/rovs-vpc-cni-lite/api/v1alpha1"
	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"
	"github.com/IBM/rovs-vpc-cni-lite/pkg/vpc"
)

const (
	reasonVPCUnavailable = "VPC data unavailable"
	reasonVPCLoading     = "VPC data loading"
	reasonVMStarting     = "VM is starting"
	reasonNotManaged     = "not checked: this network is not managed by this tool"
)

// privateRanges are the ranges that never count as public addresses. IBM
// service ranges (161.26/16, 166.8/14) are treated as private.
var privateRanges = mustParseCIDRs("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "161.26.0.0/16", "166.8.0.0/14")

func mustParseCIDRs(cidrs ...string) []*net.IPNet {
	out := make([]*net.IPNet, 0, len(cidrs))
	for _, c := range cidrs {
		_, n, err := net.ParseCIDR(c)
		if err != nil {
			panic(err)
		}
		out = append(out, n)
	}
	return out
}

// containsPublicAddresses reports whether a CIDR can match public addresses:
// it is unset, unparseable, or not fully inside a private range.
func containsPublicAddresses(cidr string) bool {
	if cidr == "" {
		return true
	}
	_, n, err := net.ParseCIDR(cidr)
	if err != nil {
		return true
	}
	ones, _ := n.Mask.Size()
	for _, p := range privateRanges {
		pOnes, _ := p.Mask.Size()
		if p.Contains(n.IP) && ones >= pOnes {
			return false
		}
	}
	return true
}

// BuildVMPath works out how each interface of a VM reaches the internet and
// how the internet reaches it. v may be nil when vpcErr is set. While the
// first VPC snapshot loads (ErrVPCPending), the VPC hops are not checked and
// the path is marked pending, not failed.
func BuildVMPath(vm VMInfo, cl *ClusterSnapshot, v *VPCSnapshot, vpcErr error) model.VMPath {
	p := model.VMPath{Namespace: vm.Namespace, Name: vm.Name, Interfaces: []model.InterfacePath{}}
	// noVPC is the reason given on hops that need VPC data when v is nil.
	noVPC := reasonVPCUnavailable
	switch {
	case errors.Is(vpcErr, ErrVPCPending):
		p.VPCPending, noVPC = true, reasonVPCLoading
		v = nil
	case vpcErr != nil:
		p.VPCError = reasonVPCUnavailable
		v = nil
	}
	p.VPCFetchedAt = vpcFetchedAt(v)
	for _, iface := range vm.Interfaces {
		p.Interfaces = append(p.Interfaces, withLoadBalancers(interfacePaths(vm, iface, cl, v, noVPC), vm, iface, cl)...)
	}
	if len(vm.Interfaces) == 0 {
		// Nothing to check is not the same as nothing connected: a running VM is not-checked.
		p.State = vmWithoutInterfacesState(vm)
		p.Summary = "no network interfaces"
		return p
	}
	p.State = vmState(p.Interfaces)
	p.Summary = summarize(p.Interfaces)
	return p
}

// vmWithoutInterfacesState follows the VM's own state; a running VM is not-checked.
func vmWithoutInterfacesState(vm VMInfo) string {
	if s := localNetVMHop(vm, VMInterface{}).State; s != model.HopOK {
		return s
	}
	return model.HopNotChecked
}

// vpcFetchedAt is when the snapshot was fetched, RFC3339, or "" with none.
func vpcFetchedAt(v *VPCSnapshot) string {
	if v == nil {
		return ""
	}
	return v.FetchedAt.UTC().Format(time.RFC3339)
}

// interfacePaths picks the path rules for one interface. It returns more than
// one path only when several gateways serve the interface's network.
func interfacePaths(vm VMInfo, iface VMInterface, cl *ClusterSnapshot, v *VPCSnapshot, noVPC string) []model.InterfacePath {
	if iface.Pod {
		return []model.InterfacePath{podNetworkPath(vm, iface)}
	}
	nw, known := cl.Networks[iface.NetworkKey]
	switch {
	case known && (nw.Management == ManagementManaged || nw.Management == ManagementAdopted):
		return []model.InterfacePath{buildLocalNetPath(vm, iface, nw, cl, v, noVPC)}
	case known && nw.Management == ManagementLayer2:
		gws := gatewaysServing(cl, iface.NetworkKey)
		if len(gws) == 0 {
			return []model.InterfacePath{internalOnlyPath(iface, nw)}
		}
		out := make([]model.InterfacePath, 0, len(gws))
		for _, g := range gws {
			ip := buildGatewayPath(vm, iface, nw, g, cl, v, noVPC)
			if len(gws) > 1 {
				markGatewayAmbiguous(&ip)
			}
			out = append(out, ip)
		}
		return out
	}
	return []model.InterfacePath{notManagedPath(vm, iface, nw, v)}
}

func newInterfacePath(iface VMInterface, n NetworkInfo) model.InterfacePath {
	return model.InterfacePath{
		Interface: iface.Name, NetworkKey: iface.NetworkKey, NetworkName: n.Name, NetworkKind: n.Kind,
		Management: n.Management, Outbound: []model.Hop{}, Inbound: []model.Hop{},
		InboundEntries: []model.InboundEntry{},
	}
}

// podNetworkPath is case E: the cluster's own network, not checked further.
func podNetworkPath(vm VMInfo, iface VMInterface) model.InterfacePath {
	ip := newInterfacePath(iface, NetworkInfo{})
	if vmHop := localNetVMHop(vm, iface); vmHop.State == model.HopNone {
		ip.Outbound = []model.Hop{vmHop}
		ip.State = interfaceState(ip)
		return ip
	}
	ip.Outbound = []model.Hop{notChecked("pod-network", "", "cluster pod network: traffic leaves through the cluster's own routing")}
	ip.State = interfaceState(ip)
	return ip
}

// internalOnlyPath is case C: a Layer2 network that no gateway serves.
func internalOnlyPath(iface VMInterface, n NetworkInfo) model.InterfacePath {
	ip := newInterfacePath(iface, n)
	hop := model.Hop{Kind: "internal", State: model.HopNone, Reason: "internal only: no gateway serves this network"}
	ip.Outbound, ip.Inbound = []model.Hop{hop}, []model.Hop{hop}
	ip.State = interfaceState(ip)
	return ip
}

// notManagedPath is case D: the VM and network hops, then a stop. When the
// VPC data has a VPC interface for the VM's MAC, a hop after the network
// names it, its subnet and any floating IP, without judging them.
func notManagedPath(vm VMInfo, iface VMInterface, n NetworkInfo, v *VPCSnapshot) model.InterfacePath {
	if n.Name == "" {
		n.Name = iface.NetworkKey
	}
	ip := newInterfacePath(iface, n)
	vmHop := localNetVMHop(vm, iface)
	netHop := model.Hop{Kind: "network", Name: n.Name, State: model.HopOK, Reason: "not managed by this tool"}
	stop := notChecked("exit", "", reasonNotManaged)
	ip.Outbound = []model.Hop{vmHop, netHop}
	if vniHop, ok := notManagedVNIHop(iface, v); ok {
		ip.Outbound = append(ip.Outbound, vniHop)
	}
	ip.Outbound = append(ip.Outbound, stop)
	ip.Inbound = []model.Hop{stop, netHop, vmHop}
	ip.State = interfaceState(ip)
	return ip
}

// notManagedVNIHop lists the VPC interface that carries the interface's MAC
// on a network this tool does not manage, if the VPC data has one.
func notManagedVNIHop(iface VMInterface, v *VPCSnapshot) (model.Hop, bool) {
	if v == nil || iface.MAC == "" {
		return model.Hop{}, false
	}
	vni, ok := v.VNIsByMAC[strings.ToLower(iface.MAC)]
	if !ok {
		return model.Hop{}, false
	}
	subnet := v.Subnets[vni.SubnetID].Name
	if subnet == "" {
		subnet = vni.SubnetID
	}
	reason := "VPC interface " + vni.Name + " on subnet " + subnet
	if fip := floatingIPFor(v, vni); fip != nil {
		reason += "; floating IP " + fip.Address
	}
	return notChecked("vni", vni.Name, reason+". Not checked: this network is not managed by this tool"), true
}

// markGatewayAmbiguous replaces the gateway hop when several gateways serve
// the network: which one the VM uses depends on its own default route.
func markGatewayAmbiguous(ip *model.InterfacePath) {
	for _, hops := range [][]model.Hop{ip.Outbound, ip.Inbound} {
		for i := range hops {
			if hops[i].Kind == "gateway" {
				hops[i] = notChecked("gateway", hops[i].Name, "more than one gateway serves this network; the VM's own default route decides which one it uses")
			}
		}
	}
	ip.State = interfaceState(*ip)
}

// vmState is the worst interface state: broken, then warning, then
// not-checked, then ok. A VM whose interfaces are all none is none.
func vmState(ifaces []model.InterfacePath) string {
	state := model.HopNone
	for _, ip := range ifaces {
		if stateRank(ip.State) > stateRank(state) {
			state = ip.State
		}
	}
	return state
}

func stateRank(s string) int {
	switch s {
	case model.HopBroken:
		return 4
	case model.HopWarning:
		return 3
	case model.HopNotChecked:
		return 2
	case model.HopOK:
		return 1
	}
	return 0
}

// summarize gives one clause per interface, in the VM's interface order. When
// several gateways serve an interface, its worst path stands for it (the first
// on a tie).
func summarize(ifaces []model.InterfacePath) string {
	var order []string
	chosen := map[string]model.InterfacePath{}
	for _, ip := range ifaces {
		cur, seen := chosen[ip.Interface]
		if !seen {
			order = append(order, ip.Interface)
		}
		if !seen || stateRank(ip.State) > stateRank(cur.State) {
			chosen[ip.Interface] = ip
		}
	}
	var clauses []string
	for _, name := range order {
		clauses = append(clauses, name+": "+interfaceClause(chosen[name])+".")
	}
	return strings.Join(clauses, " ")
}

func interfaceClause(ip model.InterfacePath) string {
	switch ip.State {
	case model.HopBroken, model.HopWarning:
		word := "blocked"
		if ip.State == model.HopWarning {
			word = "warning"
		}
		for _, h := range append(append([]model.Hop{}, ip.Outbound...), ip.Inbound...) {
			if h.State == ip.State {
				return word + ", " + h.Reason
			}
		}
	case model.HopNotChecked:
		return "not checked"
	case model.HopNone:
		if len(ip.Outbound) > 0 && ip.Outbound[0].Kind == "vm" {
			return "VM is stopped"
		}
		return "internal only"
	}
	out := "internal only"
	for _, h := range ip.Outbound {
		if h.Kind == "exit" && h.State == model.HopOK {
			out = "reaches the internet through " + strings.TrimPrefix(h.Reason, "out through ")
		}
	}
	for _, h := range ip.Inbound {
		if h.State == model.HopNone {
			return out + "; no inbound path"
		}
	}
	return out + "; reachable from the internet"
}

func buildLocalNetPath(vm VMInfo, iface VMInterface, n NetworkInfo, cl *ClusterSnapshot, v *VPCSnapshot, noVPC string) model.InterfacePath {
	ip := model.InterfacePath{
		Interface: iface.Name, NetworkKey: iface.NetworkKey, NetworkName: n.Name, NetworkKind: n.Kind,
		Management: n.Management, InboundEntries: []model.InboundEntry{},
	}
	vmHop := localNetVMHop(vm, iface)
	netHop := localNetNetworkHop(n, v)
	vniHop, vni, found := localNetVNIHop(iface, n, cl, v, noVPC)

	// pending explains why hops that depend on the VNI cannot be evaluated.
	pending := ""
	switch {
	case iface.MAC == "":
		pending = "interface has no MAC yet"
	case v == nil:
		pending = noVPC
	case !found:
		pending = "no VPC interface to check"
	}

	exit := notChecked("exit", "", pending)
	fipHop := notChecked("floating-ip", "", pending)
	sgHop := notChecked("security-group", "", pending)
	var fip *vpc.FloatingIP
	if pending == "" {
		fip = floatingIPFor(v, vni)
		exit = localNetExitHop(v, vni, fip)
	}
	internet := model.Hop{Kind: "internet", Name: "internet", State: model.HopNotChecked, Reason: "not reached"}
	if exit.State == model.HopOK {
		internet.State, internet.Reason = model.HopOK, ""
	}
	ip.Outbound = []model.Hop{vmHop, netHop, vniHop, exit, internet}

	inInternet := model.Hop{Kind: "internet", Name: "internet", State: model.HopOK}
	ip.Inbound = []model.Hop{inInternet}
	switch {
	case pending != "":
		ip.Inbound = append(ip.Inbound, fipHop, sgHop, vniHop, vmHop)
	case fip == nil:
		ip.Inbound = append(ip.Inbound, model.Hop{Kind: "floating-ip", Name: "floating IP", State: model.HopNone, Reason: "no inbound path"})
	default:
		fipHop = model.Hop{
			Kind: "floating-ip", Name: fip.Name, State: model.HopOK,
			Reason: "floating IP " + fip.Address, Link: "/vpc-networking/floating-ips/" + fip.ID,
		}
		if !vni.EnableInfrastructureNat {
			fipHop.State, fipHop.Reason = model.HopNotChecked, fipWithoutNATReason(fip)
		}
		sgHop, ip.InboundEntries = localNetSecurityGroupHop(v, vni, fip)
		ip.Inbound = append(ip.Inbound, fipHop, sgHop, vniHop, vmHop)
	}
	ip.State = interfaceState(ip)
	return ip
}

func notChecked(kind, name, reason string) model.Hop {
	return model.Hop{Kind: kind, Name: name, State: model.HopNotChecked, Reason: reason}
}

// interfaceState: none if the VM is stopped, else the worst hop (broken, then
// warning, then not-checked, then ok). A none hop never raises the state; an
// interface with no ok hop at all is none.
func interfaceState(ip model.InterfacePath) string {
	if len(ip.Outbound) > 0 && ip.Outbound[0].Kind == "vm" && ip.Outbound[0].State == model.HopNone {
		return model.HopNone
	}
	state := model.HopNone
	for _, h := range append(append([]model.Hop{}, ip.Outbound...), ip.Inbound...) {
		if stateRank(h.State) > stateRank(state) {
			state = h.State
		}
	}
	return state
}

func localNetVMHop(vm VMInfo, iface VMInterface) model.Hop {
	h := model.Hop{
		Kind: "vm", Name: vm.Name,
		Link: fmt.Sprintf("/k8s/ns/%s/kubevirt.io~v1~VirtualMachine/%s", vm.Namespace, vm.Name),
	}
	status := vm.PrintableStatus
	if status == "" {
		status = vm.Phase
	}
	switch {
	case vm.Running && iface.IP != "":
		h.State, h.Reason = model.HopOK, "running at "+iface.IP
	case vm.Running:
		h.State, h.Reason = model.HopOK, "running, no IP reported yet"
	case vmErrorStatuses[status]:
		h.State, h.Reason = model.HopBroken, "VM is in status "+status
	case vmStartingStatuses[status]:
		h.State, h.Reason = model.HopNotChecked, reasonVMStarting
	case status == "Stopped" || status == "Stopping" || vm.RunStrategy == "Halted" || (vm.RunStrategy == "Manual" && !vm.HasVMI):
		h.State, h.Reason = model.HopNone, "VM is stopped"
	case !vm.HasVMI:
		h.State, h.Reason = model.HopBroken, "VM is not running"
	default:
		h.State, h.Reason = model.HopNotChecked, "VM is in status "+status
	}
	return h
}

// vmErrorStatuses are the VM printable statuses and VMI phases that mean the
// VM failed to run.
var vmErrorStatuses = map[string]bool{
	"CrashLoopBackOff": true, "ErrorUnschedulable": true, "ErrImagePull": true, "ImagePullBackOff": true,
	"ErrorPvcNotFound": true, "ErrorDataVolumeNotFound": true, "DataVolumeError": true, "Failed": true,
}

// vmStartingStatuses are the statuses of a VM on its way up, including a disk
// import and a migration.
var vmStartingStatuses = map[string]bool{
	"Starting": true, "Provisioning": true, "WaitingForVolumeBinding": true, "Migrating": true,
	"WaitingForReceiver": true, "Pending": true, "Scheduling": true, "Scheduled": true,
}

// localNetNetworkHop judges the network's subnet. When the VPC data has the
// subnet, it names the subnet's network ACL, which is not evaluated.
func localNetNetworkHop(n NetworkInfo, v *VPCSnapshot) model.Hop {
	h := model.Hop{Kind: "network", Name: n.Name}
	switch {
	case n.SubnetError != "":
		h.State, h.Reason = model.HopBroken, n.SubnetError
	case n.SubnetID == "":
		h.State, h.Reason = model.HopNotChecked, "subnet being created"
	default:
		h.State, h.Reason = model.HopOK, "subnet "+n.SubnetID
		if v != nil {
			if acl := v.Subnets[n.SubnetID].NetworkACLName; acl != "" {
				h.Reason += "; network ACL " + acl + " not evaluated"
			}
		}
	}
	return h
}

// localNetVNIHop finds the VNI that carries the interface's MAC in the VPC,
// checks that it is on the network's subnet and usable, then checks the
// cluster side of its attachment.
func localNetVNIHop(iface VMInterface, n NetworkInfo, cl *ClusterSnapshot, v *VPCSnapshot, noVPC string) (model.Hop, vpc.VNI, bool) {
	h := model.Hop{Kind: "vni"}
	switch {
	case iface.MAC == "":
		h.State, h.Reason = model.HopNotChecked, "interface has no MAC yet"
		return h, vpc.VNI{}, false
	case v == nil:
		h.State, h.Reason = model.HopNotChecked, noVPC
		return h, vpc.VNI{}, false
	}
	mac := strings.ToLower(iface.MAC)
	vni, ok := v.VNIsByMAC[mac]
	if !ok {
		h.State = model.HopBroken
		h.Reason = "no VPC interface for this VM's MAC; the VPC drops its traffic. Create the VM through VPCVirtualMachine."
		return h, vpc.VNI{}, false
	}
	h.Name, h.Link = vni.Name, "/vpc-networking/vnis/"+vni.ID
	switch {
	case n.SubnetID != "" && vni.SubnetID != n.SubnetID:
		h.State, h.Reason = model.HopBroken, "the VPC interface for this MAC is on another subnet, not this network's; the VPC drops its traffic"
		return h, vni, true
	case vni.Status == "failed" || vni.Status == "suspended":
		h.State, h.Reason = model.HopBroken, "VPC interface is in state "+vni.Status
		return h, vni, true
	case vni.Status != "" && vni.Status != "stable":
		h.State, h.Reason = model.HopNotChecked, "VPC interface is "+vni.Status
		return h, vni, true
	}
	cr, hasCR := cl.VNICRsByMAC[mac]
	switch {
	case !hasCR:
		h.State, h.Reason = model.HopOK, "attachment not checked: VNI not managed by this tool"
	case cl.isROVS():
		// Only ROVS mode attaches a VNI to a worker and records it.
		if cr.Attached {
			h.State, h.Reason = model.HopOK, "VNI attached"
		} else {
			h.State, h.Reason = model.HopBroken, "VNI is not attached to the cluster"
		}
	case cr.SyncStatus == "Synced":
		h.State, h.Reason = model.HopOK, "VNI synced"
	case cr.SyncStatus == "Failed":
		h.State, h.Reason = model.HopBroken, "the operator could not sync this VNI with the VPC"
	default:
		h.State, h.Reason = model.HopNotChecked, "VNI is being set up"
	}
	return h, vni, true
}

func floatingIPFor(v *VPCSnapshot, vni vpc.VNI) *vpc.FloatingIP {
	for i := range v.FloatingIPs {
		if v.FloatingIPs[i].Target == vni.ID {
			return &v.FloatingIPs[i]
		}
	}
	return nil
}

// fipWithoutNATReason: with infrastructure NAT off the VPC does not translate
// the floating IP, so the path works only if the guest holds the address.
func fipWithoutNATReason(fip *vpc.FloatingIP) string {
	return "floating IP " + fip.Address + " with infrastructure NAT off: the guest must hold the public address itself; not checked"
}

func localNetExitHop(v *VPCSnapshot, vni vpc.VNI, fip *vpc.FloatingIP) model.Hop {
	h := model.Hop{Kind: "exit"}
	if fip != nil {
		h.Name, h.State = fip.Name, model.HopOK
		h.Reason = "out through floating IP " + fip.Address
		h.Link = "/vpc-networking/floating-ips/" + fip.ID
		if !vni.EnableInfrastructureNat {
			h.State, h.Reason = model.HopNotChecked, fipWithoutNATReason(fip)
		}
		return h
	}
	subnet, ok := v.Subnets[vni.SubnetID]
	if !ok {
		h.State, h.Reason = model.HopNotChecked, "subnet not found in VPC data"
		return h
	}
	if subnet.PublicGatewayID == "" {
		// No way out can be intended for an internal-only VM: a warning.
		h.State = model.HopWarning
		h.Reason = "no way out: no floating IP and the subnet has no public gateway"
		return h
	}
	name := v.PublicGateways[subnet.PublicGatewayID].Name
	if name == "" {
		name = subnet.PublicGatewayName
	}
	if name == "" {
		name = subnet.PublicGatewayID
	}
	h.Name, h.State, h.Reason = name, model.HopOK, "out through public gateway "+name
	return h
}

// localNetSecurityGroupHop lists what the VNI's security groups let in from
// the internet. Rules from other security groups or private ranges are named
// as other inbound sources.
func localNetSecurityGroupHop(v *VPCSnapshot, vni vpc.VNI, fip *vpc.FloatingIP) (model.Hop, []model.InboundEntry) {
	h := model.Hop{Kind: "security-group"}
	if len(vni.SecurityGroupIDs) > 0 {
		id := vni.SecurityGroupIDs[0]
		h.Name = v.SGNames[id]
		if len(vni.SecurityGroupIDs) == 1 {
			h.Link = "/vpc-networking/security-groups/" + id
		}
	}
	entries := []model.InboundEntry{}
	var allowed, others []string
	for _, sgID := range vni.SecurityGroupIDs {
		for _, r := range v.SGRules[sgID] {
			if r.Direction != "inbound" {
				continue
			}
			if ruleFromInternet(r) {
				proto, port := ruleProtocol(r), rulePort(r)
				allowed = append(allowed, "allows "+describeRule(proto, port)+" from the internet")
				entries = append(entries, model.InboundEntry{
					Via: "floating IP " + fip.Address, Protocol: proto, Port: port,
					State: model.HopOK, Reason: "allowed by security group " + sgLabel(v, sgID),
				})
				continue
			}
			if r.Remote.SecurityGroupID != "" {
				others = append(others, sgLabel(v, r.Remote.SecurityGroupID))
			} else {
				others = append(others, r.Remote.CIDRBlock)
			}
		}
	}
	if len(allowed) == 0 {
		h.State = model.HopBroken
		h.Reason = "floating IP present but no security group rule admits internet traffic"
		return h, entries
	}
	h.State = model.HopOK
	h.Reason = strings.Join(allowed, "; ")
	if len(others) > 0 {
		h.Reason += "; other inbound sources: " + strings.Join(others, ", ")
	}
	return h, entries
}

// ruleFromInternet reports whether a rule's remote can be internet addresses:
// not another security group, and a CIDR that can contain public addresses.
func ruleFromInternet(r vpc.SecurityGroupRule) bool {
	return r.Remote.SecurityGroupID == "" && containsPublicAddresses(r.Remote.CIDRBlock)
}

func sgLabel(v *VPCSnapshot, id string) string {
	if name := v.SGNames[id]; name != "" {
		return name
	}
	return id
}

// ruleProtocol names a rule's protocol. The SDK spells an all-protocol rule
// "any" (older API versions "all"); both read as "all".
func ruleProtocol(r vpc.SecurityGroupRule) string {
	if r.Protocol == "" || r.Protocol == "any" {
		return "all"
	}
	return r.Protocol
}

// ruleMatchesProtocol: "all" matches every protocol and "icmp_tcp_udp" matches
// each of the three.
func ruleMatchesProtocol(ruleProto, proto string) bool {
	switch ruleProto {
	case "all", proto:
		return true
	case "icmp_tcp_udp":
		return proto == "icmp" || proto == "tcp" || proto == "udp"
	}
	return false
}

func rulePort(r vpc.SecurityGroupRule) string {
	switch {
	case r.PortMin == nil || r.PortMax == nil:
		return ""
	case *r.PortMin == *r.PortMax:
		return fmt.Sprint(*r.PortMin)
	}
	return fmt.Sprintf("%d-%d", *r.PortMin, *r.PortMax)
}

func describeRule(proto, port string) string {
	switch {
	case proto == "all":
		return "all traffic"
	case proto == "icmp_tcp_udp":
		return "icmp, tcp and udp"
	case port == "":
		return proto
	}
	return proto + " " + port
}

// gatewaysServing returns every gateway that serves the network, by name.
func gatewaysServing(cl *ClusterSnapshot, networkKey string) []*GatewayInfo {
	var out []*GatewayInfo
	for i := range cl.Gateways {
		for _, k := range cl.Gateways[i].NetworkKeys {
			if k == networkKey {
				out = append(out, &cl.Gateways[i])
				break
			}
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}

const reasonInternalRouter = "internal router only: no route to the internet"

// buildGatewayPath is case B: a VM on a Layer2 network behind a gateway.
func buildGatewayPath(vm VMInfo, iface VMInterface, n NetworkInfo, g *GatewayInfo, cl *ClusterSnapshot, v *VPCSnapshot, noVPC string) model.InterfacePath {
	ip := model.InterfacePath{
		Interface: iface.Name, NetworkKey: iface.NetworkKey, NetworkName: n.Name, NetworkKind: n.Kind,
		Management: n.Management, InboundEntries: []model.InboundEntry{},
	}
	vmHop := localNetVMHop(vm, iface)
	netHop := model.Hop{
		Kind: "network", Name: n.Name, State: model.HopOK, Reason: "Layer2 (no VPC side)",
	}
	gwHop := gatewayHop(g)
	upHop := gatewayUplinkHop(g, cl, v)

	exit := model.Hop{Kind: "exit", State: model.HopNone, Reason: reasonInternalRouter}
	internet := model.Hop{Kind: "internet", Name: "internet", State: model.HopNone, Reason: reasonInternalRouter}
	if g.HasUplink {
		exit = gatewayExitHop(g, cl, v, noVPC)
		internet = model.Hop{Kind: "internet", Name: "internet", State: model.HopNotChecked, Reason: "not reached"}
		if exit.State == model.HopOK {
			internet.State, internet.Reason = model.HopOK, ""
		}
	}
	ip.Outbound = []model.Hop{vmHop, netHop, gwHop, upHop, exit, internet}

	ip.Inbound = []model.Hop{{Kind: "internet", Name: "internet", State: model.HopOK}}
	entries, rules := gatewayForwards(g, iface.IP)
	addr := g.FloatingIP
	if addr == "" {
		addr = g.PARCIDR
	}
	if !g.HasUplink || addr == "" || len(rules) == 0 {
		ip.Inbound = append(ip.Inbound, model.Hop{Kind: "public-address", Name: "public address", State: model.HopNone, Reason: "no inbound path"})
		ip.State = interfaceState(ip)
		return ip
	}
	pubHop := model.Hop{Kind: "public-address", Name: addr, State: model.HopOK, Reason: "floating IP " + g.FloatingIP}
	if g.FloatingIP == "" {
		pubHop.Reason = "public address range " + g.PARCIDR
	}
	sgHop, fwHop := gatewayControlHops(g, v, noVPC)
	for i, r := range rules {
		var blockedBy string
		entries[i].State, entries[i].Reason, blockedBy = gatewayForwardState(g, v, r, iface.IP, noVPC)
		switch blockedBy {
		case "security-group":
			sgHop = brokenHop(sgHop, fmt.Sprintf("blocks port-forward to port %d", r.ExternalPort))
		case "firewall":
			fwHop = brokenHop(fwHop, fmt.Sprintf("drops port-forward to port %d", r.InternalPort))
		}
	}
	ip.InboundEntries = entries
	ip.Inbound = append(ip.Inbound, pubHop, sgHop, fwHop, gwHop, netHop, vmHop)
	ip.State = interfaceState(ip)
	return ip
}

func brokenHop(h model.Hop, reason string) model.Hop {
	if h.State == model.HopBroken {
		h.Reason += "; " + reason
		return h
	}
	h.State, h.Reason = model.HopBroken, reason
	return h
}

func gatewayHop(g *GatewayInfo) model.Hop {
	h := model.Hop{Kind: "gateway", Name: g.Name}
	switch {
	case (g.Phase == "Failed" || g.Phase == "Error") && g.PodReady:
		// The operator writes Error on transient failures while the router
		// keeps forwarding.
		h.State, h.Reason = model.HopNotChecked, "gateway reports phase "+g.Phase+", but its router pod is ready"
	case g.Phase == "Failed" || g.Phase == "Error":
		h.State, h.Reason = model.HopBroken, "gateway is in phase "+g.Phase
	case g.Phase != "Ready":
		h.State, h.Reason = model.HopNotChecked, "gateway is still starting"
	case !g.PodReady:
		h.State, h.Reason = model.HopBroken, "router pod is not ready"
	default:
		h.State, h.Reason = model.HopOK, "gateway ready"
	}
	return h
}

func gatewayUplinkHop(g *GatewayInfo, cl *ClusterSnapshot, v *VPCSnapshot) model.Hop {
	h := model.Hop{Kind: "uplink"}
	if !g.HasUplink {
		h.State, h.Reason = model.HopNone, reasonInternalRouter
		return h
	}
	h.Name = g.UplinkVNIID
	if g.UplinkVNIID != "" {
		h.Link = "/vpc-networking/vnis/" + g.UplinkVNIID
	}
	if v != nil {
		if vni, ok := v.VNIsByID[g.UplinkVNIID]; ok && vni.Name != "" {
			h.Name = vni.Name
		}
	}
	up, found := cl.Networks[g.UplinkNetworkKey]
	switch {
	case !found:
		h.State, h.Reason = model.HopBroken, "uplink network not found"
		return h
	case up.SubnetError != "":
		h.State, h.Reason = model.HopBroken, up.SubnetError
		return h
	case up.SubnetID == "":
		h.State, h.Reason = model.HopNotChecked, "uplink subnet being created"
		return h
	}
	switch {
	case !cl.isROVS():
		// Outside ROVS mode the operator does not record an uplink attachment.
		h.State, h.Reason = model.HopOK, "uplink VNI in place; attachment is not tracked on this cluster type"
	case !g.UplinkAttached:
		h.State, h.Reason = model.HopBroken, "uplink VNI is not attached"
	default:
		h.State, h.Reason = model.HopOK, "uplink VNI attached"
	}
	return h
}

// gatewayExitHop: floating IP, then public address range, then the uplink
// subnet's public gateway.
func gatewayExitHop(g *GatewayInfo, cl *ClusterSnapshot, v *VPCSnapshot, noVPC string) model.Hop {
	h := model.Hop{Kind: "exit"}
	switch {
	case g.FloatingIP != "":
		h.Name, h.State, h.Reason = g.FloatingIP, model.HopOK, "out through gateway floating IP "+g.FloatingIP
		return h
	case g.PARCIDR != "":
		h.Name, h.State, h.Reason = g.PARCIDR, model.HopOK, "out through public address range "+g.PARCIDR
		return h
	case v == nil:
		h.State, h.Reason = model.HopNotChecked, noVPC
		return h
	}
	subnet, ok := v.Subnets[cl.Networks[g.UplinkNetworkKey].SubnetID]
	if !ok {
		h.State, h.Reason = model.HopNotChecked, "subnet not found in VPC data"
		return h
	}
	if subnet.PublicGatewayID == "" {
		// No way out can be intended for an internal-only VM: a warning.
		h.State = model.HopWarning
		h.Reason = "gateway has no public address and its uplink subnet has no public gateway"
		return h
	}
	name := v.PublicGateways[subnet.PublicGatewayID].Name
	if name == "" {
		name = subnet.PublicGatewayName
	}
	if name == "" {
		name = subnet.PublicGatewayID
	}
	h.Name, h.State, h.Reason = name, model.HopOK, "out through the uplink subnet's public gateway "+name
	return h
}

// gatewayForwards returns the DNAT rules that send traffic to vmIP, with an
// inbound entry for each (state and reason are filled in later).
func gatewayForwards(g *GatewayInfo, vmIP string) ([]model.InboundEntry, []v1alpha1.DNATRule) {
	entries := []model.InboundEntry{}
	var rules []v1alpha1.DNATRule
	if vmIP == "" {
		return entries, nil
	}
	for _, r := range g.DNAT {
		if r.InternalAddress != vmIP {
			continue
		}
		ext := r.ExternalAddress
		if ext == "" {
			ext = g.FloatingIP
		}
		if ext == "" {
			ext = g.PARCIDR
		}
		entries = append(entries, model.InboundEntry{
			Via: fmt.Sprintf("%s:%d", ext, r.ExternalPort), Protocol: r.Protocol, Port: fmt.Sprint(r.ExternalPort),
		})
		rules = append(rules, r)
	}
	return entries, rules
}

// gatewayForwardState checks a port-forward against the uplink VNI's security
// groups (external port), then the gateway firewall (internal port). The first
// that blocks decides the reason; blockedBy names it ("security-group" or
// "firewall"), or is empty.
func gatewayForwardState(g *GatewayInfo, v *VPCSnapshot, r v1alpha1.DNATRule, vmIP, noVPC string) (state, reason, blockedBy string) {
	if v == nil {
		return model.HopNotChecked, noVPC, ""
	}
	vni, ok := v.VNIsByID[g.UplinkVNIID]
	if !ok {
		return model.HopNotChecked, "uplink VNI not found in VPC data", ""
	}
	if !securityGroupsAdmitInternet(v, vni.SecurityGroupIDs, r.Protocol, int64(r.ExternalPort)) {
		return model.HopBroken, fmt.Sprintf("port-forward to port %d exists but the gateway's security group does not admit it from the internet", r.ExternalPort), "security-group"
	}
	if !firewallAllows(g.Firewall, r.Protocol, r.InternalPort, vmIP) {
		if r.InternalPort != r.ExternalPort {
			return model.HopBroken, fmt.Sprintf("port-forward to port %d (internal port %d) exists but the gateway firewall drops it", r.ExternalPort, r.InternalPort), "firewall"
		}
		return model.HopBroken, fmt.Sprintf("port-forward to port %d exists but the gateway firewall drops it", r.ExternalPort), "firewall"
	}
	return model.HopOK, fmt.Sprintf("forwarded to %s:%d", vmIP, r.InternalPort), ""
}

// gatewayControlHops are the uplink security group and firewall hops before
// any port-forward has been judged against them.
func gatewayControlHops(g *GatewayInfo, v *VPCSnapshot, noVPC string) (model.Hop, model.Hop) {
	sg := model.Hop{Kind: "uplink-security-group", State: model.HopOK, Reason: "admits the forwarded ports from the internet"}
	if v == nil {
		sg.State, sg.Reason = model.HopNotChecked, noVPC
	} else if vni, ok := v.VNIsByID[g.UplinkVNIID]; !ok {
		sg.State, sg.Reason = model.HopNotChecked, "uplink VNI not found in VPC data"
	} else if len(vni.SecurityGroupIDs) > 0 {
		sg.Name = v.SGNames[vni.SecurityGroupIDs[0]]
		if len(vni.SecurityGroupIDs) == 1 {
			sg.Link = "/vpc-networking/security-groups/" + vni.SecurityGroupIDs[0]
		}
	}
	fw := model.Hop{Kind: "gateway-firewall", Name: g.Name, State: model.HopOK, Reason: "firewall off: everything is let through"}
	if firewallActive(g.Firewall) {
		fw.Reason = "lets the forwarded ports through"
	}
	return sg, fw
}

// securityGroupsAdmitInternet reports whether any inbound rule on the groups
// lets proto traffic to port in from the internet.
func securityGroupsAdmitInternet(v *VPCSnapshot, sgIDs []string, proto string, port int64) bool {
	for _, sgID := range sgIDs {
		for _, r := range v.SGRules[sgID] {
			if r.Direction != "inbound" || !ruleFromInternet(r) {
				continue
			}
			if !ruleMatchesProtocol(ruleProtocol(r), proto) {
				continue
			}
			if r.PortMin != nil && r.PortMax != nil && (port < *r.PortMin || port > *r.PortMax) {
				continue
			}
			return true
		}
	}
	return false
}

func firewallActive(f *v1alpha1.GatewayFirewall) bool {
	return f != nil && f.Enabled && len(f.Rules) > 0
}

// firewallAllows applies the inbound rules in ascending priority; the first
// match decides, and no match drops.
func firewallAllows(f *v1alpha1.GatewayFirewall, proto string, port int32, vmIP string) bool {
	if !firewallActive(f) {
		return true
	}
	for _, r := range f.OrderedRules() {
		if (r.Direction != "inbound" && r.Direction != "ingress") ||
			(r.Protocol != proto && r.Protocol != "all" && r.Protocol != "any") ||
			(r.Port != nil && *r.Port != port) ||
			(r.Source != "" && !containsPublicAddresses(r.Source)) ||
			!cidrContainsIP(r.Destination, vmIP) {
			continue
		}
		return r.Action == "allow" || r.Action == "accept"
	}
	return false
}

// cidrContainsIP: an empty cidr matches everything; a bare address matches itself.
func cidrContainsIP(cidr, ip string) bool {
	if cidr == "" {
		return true
	}
	if !strings.Contains(cidr, "/") {
		return cidr == ip
	}
	_, n, err := net.ParseCIDR(cidr)
	return err == nil && n.Contains(net.ParseIP(ip))
}
