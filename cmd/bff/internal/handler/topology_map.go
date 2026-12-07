package handler

import (
	"errors"
	"log/slog"
	"net/http"
	"sort"
	"strings"

	"github.com/IBM/rovs-vpc-cni-lite/cmd/bff/internal/model"

	"k8s.io/client-go/dynamic"
)

// TopologyMapHandler serves the whole-cluster topology map and the path of one
// VM. Both read every VM in the cluster, so they sit behind the same gate as
// every other route.
type TopologyMapHandler struct {
	dyn   dynamic.Interface
	cache *VPCSnapshotCache
	mode  string
}

func NewTopologyMapHandler(dyn dynamic.Interface, cache *VPCSnapshotCache, mode string) *TopologyMapHandler {
	return &TopologyMapHandler{dyn: dyn, cache: cache, mode: mode}
}

// snapshots reads the cluster and the VPC in parallel. A VPC failure, or
// ErrVPCPending while the first snapshot loads, is returned as vpcErr and
// does not fail the request; a cluster failure does.
func (h *TopologyMapHandler) snapshots(r *http.Request) (cl *ClusterSnapshot, v *VPCSnapshot, vpcErr, err error) {
	ctx := r.Context()
	refresh := r.URL.Query().Get("refresh") == "true"
	_ = runAll([]func() error{
		func() error {
			if cl, err = ReadClusterSnapshot(ctx, h.dyn); err == nil {
				cl.Mode = h.mode
			}
			return nil
		},
		func() error { v, vpcErr = h.cache.Get(ctx, refresh); return nil },
	})
	return cl, v, vpcErr, err
}

// GetMap handles GET /api/v1/topology/map[?refresh=true].
func (h *TopologyMapHandler) GetMap(w http.ResponseWriter, r *http.Request) {
	cl, v, vpcErr, err := h.snapshots(r)
	if vpcErr != nil && !errors.Is(vpcErr, ErrVPCPending) {
		slog.ErrorContext(r.Context(), "topology map: reading VPC", "error", vpcErr)
	}
	if err != nil {
		writeK8sFailure(w, r, err, "internal error", "INTERNAL")
		return
	}

	out := model.TopologyMap{
		Networks: []model.MapNetwork{},
		VMs:      []model.MapVM{},
		Gateways: []model.MapGateway{},
		Subnets:  []model.MapSubnet{},
		Internet: model.MapInternet{FloatingIPs: []string{}, PARs: []string{}},
	}
	switch {
	case errors.Is(vpcErr, ErrVPCPending):
		out.VPCPending = true
		v = nil
	case vpcErr != nil:
		out.VPCError = reasonVPCUnavailable
		v = nil
	}
	out.VPCFetchedAt = vpcFetchedAt(v)

	for _, n := range cl.Networks {
		subnetName, subnetCIDR, subnetSource := networkSubnetFacts(n, cl, v)
		mn := model.MapNetwork{
			Key: n.Key, Name: n.Name, Namespace: n.Namespace, Kind: n.Kind, Topology: n.Topology,
			Management: n.Management, State: mapNetworkState(n), SubnetID: n.SubnetID, CIDR: n.CIDR,
			VLAN: n.VLAN, SubnetName: subnetName, SubnetSource: subnetSource, GatewayName: layer2GatewayName(n, cl),
			Services: networkServices(n, cl),
		}
		if mn.CIDR == "" {
			mn.CIDR = subnetCIDR
		}
		out.Networks = append(out.Networks, mn)
	}
	sort.Slice(out.Networks, func(i, j int) bool { return out.Networks[i].Key < out.Networks[j].Key })

	for _, vm := range cl.VMs {
		path := BuildVMPath(vm, cl, v, vpcErr)
		mv := model.MapVM{
			Namespace: vm.Namespace, Name: vm.Name, Running: vm.Running,
			State: path.State, Interfaces: []model.MapVMInterface{},
		}
		mv.Out, mv.In = vmLines(path, vm)
		for _, i := range vm.Interfaces {
			mv.Interfaces = append(mv.Interfaces, model.MapVMInterface{Name: i.Name, NetworkKey: i.NetworkKey, IP: i.IP, MAC: i.MAC})
		}
		out.VMs = append(out.VMs, mv)
	}
	sort.Slice(out.VMs, func(i, j int) bool {
		a, b := out.VMs[i], out.VMs[j]
		return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
	})

	for i := range cl.Gateways {
		out.Gateways = append(out.Gateways, mapGateway(&cl.Gateways[i], cl, v))
	}
	sort.Slice(out.Gateways, func(i, j int) bool {
		a, b := out.Gateways[i], out.Gateways[j]
		return a.Namespace+"/"+a.Name < b.Namespace+"/"+b.Name
	})

	out.LoadBalancers = mapLoadBalancers(cl)

	if v != nil {
		for _, s := range v.Subnets {
			out.Subnets = append(out.Subnets, model.MapSubnet{ID: s.ID, Name: s.Name, CIDR: s.CIDR, PublicGatewayName: s.PublicGatewayName, NetworkACLName: s.NetworkACLName})
		}
		sort.Slice(out.Subnets, func(i, j int) bool { return out.Subnets[i].ID < out.Subnets[j].ID })
		for _, f := range v.FloatingIPs {
			out.Internet.FloatingIPs = append(out.Internet.FloatingIPs, f.Address)
		}
		for _, p := range v.PARs {
			out.Internet.PARs = append(out.Internet.PARs, p.CIDR)
		}
		sort.Strings(out.Internet.FloatingIPs)
		sort.Strings(out.Internet.PARs)
	}

	WriteJSON(w, http.StatusOK, out)
}

// GetVMPath handles GET /api/v1/topology/vm-path?namespace=&name=[&refresh=true].
func (h *TopologyMapHandler) GetVMPath(w http.ResponseWriter, r *http.Request) {
	ns, name := r.URL.Query().Get("namespace"), r.URL.Query().Get("name")
	if ns == "" || name == "" {
		WriteError(w, http.StatusBadRequest, "namespace and name are required", "MISSING_PARAMETER")
		return
	}
	cl, v, vpcErr, err := h.snapshots(r)
	if vpcErr != nil && !errors.Is(vpcErr, ErrVPCPending) {
		slog.ErrorContext(r.Context(), "vm path: reading VPC", "error", vpcErr)
	}
	if err != nil {
		writeK8sFailure(w, r, err, "internal error", "INTERNAL")
		return
	}
	for _, vm := range cl.VMs {
		if vm.Namespace == ns && vm.Name == name {
			WriteJSON(w, http.StatusOK, BuildVMPath(vm, cl, v, vpcErr))
			return
		}
	}
	WriteError(w, http.StatusNotFound, "VM not found", "NOT_FOUND")
}

// mapNetworkState uses the same rules as the VM path. A network this tool does
// not manage has no VPC side to judge, so it is none, never broken. A Layer2
// network has no VPC side and is always ok.
func mapNetworkState(n NetworkInfo) string {
	switch n.Management {
	case ManagementManaged, ManagementAdopted:
		return localNetNetworkHop(n, nil).State
	case ManagementLayer2:
		return model.HopOK
	}
	return model.HopNone
}

// mapGatewayState is the worse of the gateway hop and the uplink hop, as the
// VM path judges them.
// mapGateway is one gateway as the map draws it.
func mapGateway(g *GatewayInfo, cl *ClusterSnapshot, v *VPCSnapshot) model.MapGateway {
	keys := append([]string{}, g.NetworkKeys...)
	sort.Strings(keys)
	return model.MapGateway{
		Namespace: g.Namespace, Name: g.Name, State: mapGatewayState(g, cl, v),
		NetworkKeys: keys, UplinkNetworkKey: g.UplinkNetworkKey, FloatingIP: g.FloatingIP, PARCIDR: g.PARCIDR,
		HA: mapGatewayHA(g), SiteHold: g.SiteHold,
	}
}

func mapGatewayState(g *GatewayInfo, cl *ClusterSnapshot, v *VPCSnapshot) string {
	if g.SiteHold == "PilotLight" {
		return model.HopNone // no pod or uplink by design while the site is Standby
	}
	state := gatewayHop(g).State
	if up := gatewayUplinkHop(g, cl, v).State; stateRank(up) > stateRank(state) {
		state = up
	}
	return state
}

// Where a network's VPC subnet facts come from.
const (
	subnetSourceManaged = "managed"
	subnetSourceSeen    = "seen-through-vms"
	subnetSourceSeveral = "several"
	subnetSourceMissing = "not-found"
	subnetSourceNoVMs   = "no-vms"
)

// networkSubnetFacts names a LocalNet network's VPC subnet and range, and
// says where they came from. A managed network uses the subnet this tool
// created or adopted. A network this tool does not manage is judged by the
// VPC interfaces its VMs' MACs carry. Without VPC data, or for a network that
// is not a LocalNet, it returns no facts.
func networkSubnetFacts(n NetworkInfo, cl *ClusterSnapshot, v *VPCSnapshot) (name, cidr, source string) {
	if v == nil {
		return "", "", ""
	}
	switch {
	case n.Management == ManagementManaged || n.Management == ManagementAdopted:
		s, ok := v.Subnets[n.SubnetID]
		if !ok {
			return "", "", subnetSourceMissing
		}
		return s.Name, s.CIDR, subnetSourceManaged
	case !strings.EqualFold(n.Topology, "Localnet"):
		return "", "", ""
	}
	vms := 0
	subnets := map[string]bool{}
	for _, vm := range cl.VMs {
		onNetwork := false
		for _, i := range vm.Interfaces {
			if i.NetworkKey != n.Key {
				continue
			}
			onNetwork = true
			if vni, ok := v.VNIsByMAC[strings.ToLower(i.MAC)]; ok && i.MAC != "" {
				subnets[vni.SubnetID] = true
			}
		}
		if onNetwork {
			vms++
		}
	}
	switch {
	case vms == 0:
		return "", "", subnetSourceNoVMs
	case len(subnets) == 0:
		return "", "", subnetSourceMissing
	case len(subnets) > 1:
		return "", "", subnetSourceSeveral
	}
	for id := range subnets {
		s := v.Subnets[id]
		name = s.Name
		if name == "" {
			name = id
		}
		return name, s.CIDR, subnetSourceSeen
	}
	return "", "", ""
}

// layer2GatewayName is the gateway that serves a Layer2 network, the first by
// namespace/name when several do, or "".
func layer2GatewayName(n NetworkInfo, cl *ClusterSnapshot) string {
	if n.Management != ManagementLayer2 {
		return ""
	}
	best := ""
	name := ""
	for _, g := range gatewaysServing(cl, n.Key) {
		if k := g.Namespace + "/" + g.Name; best == "" || k < best {
			best, name = k, g.Name
		}
	}
	return name
}

// networkServices is what the gateway that serves a network (the first by name)
// does there: DHCP and DNS, each on or off. A segment's own override beats the
// gateway-wide switch. Nil when no gateway serves the network.
func networkServices(n NetworkInfo, cl *ClusterSnapshot) *model.MapNetworkServices {
	serving := gatewaysServing(cl, n.Key)
	if len(serving) == 0 {
		return nil
	}
	g := serving[0]
	state := func(global bool, override map[string]*bool) string {
		on := global
		if o := override[n.Key]; o != nil {
			on = *o
		}
		if on {
			return "on"
		}
		return "off"
	}
	return &model.MapNetworkServices{DHCP: state(g.DHCPEnabled, g.NetworkDHCP), DNS: state(g.DNSEnabled, g.NetworkDNS)}
}

// mapGatewayHA is the pair of router pods the map draws for a gateway, or nil
// when the gateway has no HA status.
func mapGatewayHA(g *GatewayInfo) *model.MapGatewayHA {
	if g.HA == nil {
		return nil
	}
	out := &model.MapGatewayHA{ActiveMember: g.HA.ActiveMember, StandbyReady: g.HA.StandbyReady, Members: []model.MapGatewayMember{}}
	for _, m := range g.HA.Members {
		out.Members = append(out.Members, model.MapGatewayMember{Index: m.Index, NodeName: m.NodeName, Role: m.Role, Ready: m.Ready})
	}
	return out
}
